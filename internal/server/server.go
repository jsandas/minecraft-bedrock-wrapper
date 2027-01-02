package server

import (
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gorilla/websocket"

	"github.com/jsandas/bedrock-server/internal/config"
	"github.com/jsandas/bedrock-server/internal/runner"
)

const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 10 * time.Second
	idleTimeout       = 15 * time.Second
	webSocketBufSize  = 1024
	outputLimit       = 1000
)

// Info represents the server metadata returned by /api/info.
type Info struct {
	ServerName    string `json:"serverName"`
	GameMode      string `json:"gameMode"`
	LevelName     string `json:"levelName"`
	WorldSeed     string `json:"worldSeed"`
	PlayersOnline int    `json:"playersOnline"`
	MaxPlayers    int    `json:"maxPlayers"`
}

// fileStamp captures minimal file metadata for cache invalidation.
type fileStamp struct {
	exists  bool
	modTime time.Time
	size    int64
}

func (s fileStamp) equal(other fileStamp) bool {
	if s.exists != other.exists {
		return false
	}
	if !s.exists {
		return true
	}
	return s.size == other.size && s.modTime.Equal(other.modTime)
}

func statFileStamp(root *os.Root, relPath string) (fileStamp, error) {
	fi, err := root.Stat(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fileStamp{}, nil
		}
		return fileStamp{}, err
	}
	return fileStamp{
		exists:  true,
		modTime: fi.ModTime(),
		size:    fi.Size(),
	}, nil
}

// infoCache caches disk reads for server.properties and world seed keyed by file metadata.
type infoCache struct {
	propsLoaded  bool
	propsModTime time.Time
	propsSize    int64
	props        config.ServerProperties

	seedLoaded        bool
	seedWorldDir      string
	seedPrimaryStamp  fileStamp
	seedFallbackStamp fileStamp
	seedValue         string
	lastSeedWarnKey   string
}

// Server handles the HTTP endpoints and web UI.
type Server struct {
	runner             *runner.Runner
	connections        map[*websocket.Conn]bool
	connLock           sync.RWMutex
	outputBuffer       []string
	authKey            string   // Pre-shared key for authentication
	allowedOriginHosts []string // Allowed websocket origin hosts.
	workDir            string
	infoCacheMu        sync.Mutex
	infoCache          infoCache
	logger             *slog.Logger
}

// Config holds configuration for the server.
type Config struct {
	Runner             *runner.Runner
	AuthKey            string
	AllowedOriginHosts []string
	WorkDir            string
	Logger             *slog.Logger
}

// New creates a new Server instance.
func New(cfg Config) *Server {
	if len(cfg.AllowedOriginHosts) == 0 {
		cfg.AllowedOriginHosts = []string{"localhost", "127.0.0.1", "::1"}
	}

	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	srv := &Server{
		runner:             cfg.Runner,
		connections:        make(map[*websocket.Conn]bool),
		authKey:            cfg.AuthKey,
		allowedOriginHosts: cfg.AllowedOriginHosts,
		workDir:            cfg.WorkDir,
		logger:             cfg.Logger,
	}

	// Start goroutine to handle runner output
	go srv.handleRunnerOutput()

	return srv
}

// Start begins the HTTP server.
func (s *Server) Start(addr string) error {
	// Create a new ServeMux for our routes.
	mux := http.NewServeMux()

	// Health check endpoints (no auth required)
	mux.HandleFunc("/health/live", s.handleLiveness)
	mux.HandleFunc("/health/ready", s.handleReadiness)

	// Index page doesn't require auth.
	mux.HandleFunc("/", s.handleIndex)

	// Protected routes with auth middleware.
	mux.HandleFunc("/ws", s.wsAuthMiddleware(s.handleWebSocket))
	mux.HandleFunc("/api/info", s.authMiddleware(s.handleInfo))

	server := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}

	s.logger.Info("Web server started", "addr", addr)
	return server.ListenAndServe()
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	upgrader := websocket.Upgrader{
		ReadBufferSize:  webSocketBufSize,
		WriteBufferSize: webSocketBufSize,
		CheckOrigin: func(r *http.Request) bool {
			return isAllowedOrigin(r, s.allowedOriginHostsList())
		},
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.WarnContext(r.Context(), "Error upgrading to WebSocket", "err", err)
		return
	}
	defer conn.Close()

	// Register connection
	s.connLock.Lock()
	s.connections[conn] = true
	s.connLock.Unlock()

	// Clean up on disconnect
	defer func() {
		s.connLock.Lock()
		delete(s.connections, conn)
		s.connLock.Unlock()
	}()

	// Send initial buffer without holding the mutex during network I/O.
	s.connLock.RLock()
	initialOutput := append([]string(nil), s.outputBuffer...)
	s.connLock.RUnlock()
	for _, line := range initialOutput {
		if writeErr := conn.WriteMessage(websocket.TextMessage, []byte(line)); writeErr != nil {
			return
		}
	}

	// Handle incoming messages (stdin)
	for {
		_, message, readErr := conn.ReadMessage()
		if readErr != nil {
			break
		}

		// Check if this is the authentication message.
		if len(message) > 0 && message[0] == '{' {
			continue // Skip the auth message as it's already handled by the middleware.
		}

		if writeErr := s.runner.WriteInput(string(message)); writeErr != nil {
			s.logger.WarnContext(r.Context(), "Dropping websocket input", "err", writeErr)
		}
	}
}

func (s *Server) handleRunnerOutput() {
	for line := range s.runner.GetOutputChan() {
		// Store in buffer
		s.connLock.Lock()
		s.outputBuffer = append(s.outputBuffer, line)
		// Keep buffer size reasonable
		if len(s.outputBuffer) > outputLimit {
			s.outputBuffer = s.outputBuffer[len(s.outputBuffer)-outputLimit:]
		}
		s.connLock.Unlock()

		// Broadcast to all connections.
		s.connLock.RLock()
		connections := make([]*websocket.Conn, 0, len(s.connections))
		for conn := range s.connections {
			connections = append(connections, conn)
		}
		s.connLock.RUnlock()

		deadConns := make([]*websocket.Conn, 0)
		for _, conn := range connections {
			if writeErr := conn.WriteMessage(websocket.TextMessage, []byte(line)); writeErr != nil {
				deadConns = append(deadConns, conn)
			}
		}

		if len(deadConns) == 0 {
			continue
		}

		s.connLock.Lock()
		for _, conn := range deadConns {
			if closeErr := conn.Close(); closeErr != nil {
				s.logger.Warn("Failed to close dead websocket", "err", closeErr)
			}
			delete(s.connections, conn)
		}
		s.connLock.Unlock()
	}
}

func (s *Server) allowedOriginHostsList() []string {
	if len(s.allowedOriginHosts) == 0 {
		return []string{"localhost", "127.0.0.1", "::1"}
	}
	return s.allowedOriginHosts
}

func isAllowedOrigin(r *http.Request, allowedOriginHosts []string) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}

	originURL, err := url.Parse(origin)
	if err != nil {
		return false
	}

	host := originURL.Hostname()
	if host == "" {
		return false
	}

	for _, allowedHost := range allowedOriginHosts {
		if strings.EqualFold(host, allowedHost) {
			return true
		}
	}

	return false
}

// handleLiveness responds to Kubernetes liveness probe requests.
// Returns 200 OK if the application is running.
func (s *Server) handleLiveness(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"alive"}`))
}

// handleReadiness responds to Kubernetes readiness probe requests.
// Returns 200 OK if the Minecraft server is ready to accept connections.
func (s *Server) handleReadiness(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if s.runner.IsReady() {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ready"}`))
	} else {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"not_ready"}`))
	}
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	info := s.collectInfo()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(info); err != nil {
		s.logger.WarnContext(r.Context(), "Failed to encode server info response", "err", err)
	}
}

func (s *Server) collectInfo() Info {
	info := Info{
		ServerName: config.DefaultServerName,
		GameMode:   config.DefaultGamemode,
		LevelName:  config.DefaultLevelName,
		MaxPlayers: config.DefaultMaxPlayers,
	}

	var fallbackSeed string
	if s.workDir != "" {
		if props, ok := s.cachedServerProperties(); ok {
			info.ServerName = props.ServerName
			info.GameMode = props.Gamemode
			info.LevelName = props.LevelName
			info.MaxPlayers = props.MaxPlayers
			fallbackSeed = props.LevelSeed
		}
	}

	var worldDir string
	if s.runner != nil {
		rt := s.runner.RuntimeInfo()
		info.PlayersOnline = rt.PlayersOnline
		if rt.MaxPlayers > 0 {
			info.MaxPlayers = rt.MaxPlayers
		}
		if rt.LevelName != "" {
			info.LevelName = rt.LevelName
		}
		if rt.GameMode != "" {
			info.GameMode = rt.GameMode
		}
		worldDir = rt.WorldDir
	}

	info.GameMode = formatGameMode(info.GameMode)

	if s.workDir != "" {
		if worldDir == "" && info.LevelName != "" {
			worldDir = filepath.Join("worlds", info.LevelName)
		}
		if worldDir != "" {
			info.WorldSeed = s.cachedWorldSeed(worldDir)
		}
		if info.WorldSeed == "" && fallbackSeed != "" {
			info.WorldSeed = fallbackSeed
		}
	}

	return info
}

func (s *Server) cachedServerProperties() (config.ServerProperties, bool) {
	cleanAppDir, err := filepath.Abs(s.workDir)
	if err != nil {
		s.logger.Warn("Failed to resolve app directory for server properties", "err", err)
		return config.ServerProperties{}, false
	}

	root, err := os.OpenRoot(cleanAppDir)
	if err != nil {
		s.logger.Warn("Failed to open app directory for server properties", "err", err)
		return config.ServerProperties{}, false
	}
	defer root.Close()

	fi, err := root.Stat("server.properties")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.infoCacheMu.Lock()
			s.infoCache.propsLoaded = false
			s.infoCacheMu.Unlock()
			return config.ServerProperties{}, false
		}
		s.logger.Warn("Failed to stat server properties for info endpoint", "err", err)
		return config.ServerProperties{}, false
	}

	s.infoCacheMu.Lock()
	if s.infoCache.propsLoaded && fi.ModTime().Equal(s.infoCache.propsModTime) && fi.Size() == s.infoCache.propsSize {
		cached := s.infoCache.props
		s.infoCacheMu.Unlock()
		return cached, true
	}
	s.infoCacheMu.Unlock()

	props, err := config.ReadServerProperties(cleanAppDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.logger.Warn("Failed to read server properties for info endpoint", "err", err)
		}
		return config.ServerProperties{}, false
	}

	s.infoCacheMu.Lock()
	s.infoCache.propsLoaded = true
	s.infoCache.propsModTime = fi.ModTime()
	s.infoCache.propsSize = fi.Size()
	s.infoCache.props = props
	s.infoCacheMu.Unlock()
	return props, true
}

func (s *Server) cachedWorldSeed(worldDir string) string {
	cleanAppDir, err := filepath.Abs(s.workDir)
	if err != nil {
		s.logSeedWarningOnce(worldDir, err)
		return ""
	}

	relWorldDir := worldDir
	if filepath.IsAbs(relWorldDir) {
		rel, relErr := filepath.Rel(cleanAppDir, filepath.Clean(relWorldDir))
		if relErr != nil {
			s.logSeedWarningOnce(worldDir, relErr)
			return ""
		}
		relWorldDir = rel
	}
	relWorldDir = filepath.Clean(relWorldDir)

	root, err := os.OpenRoot(cleanAppDir)
	if err != nil {
		s.logSeedWarningOnce(worldDir, err)
		return ""
	}
	defer root.Close()

	primaryStamp, primaryStatErr := statFileStamp(root, filepath.Join(relWorldDir, "level.dat"))
	if primaryStatErr != nil {
		s.infoCacheMu.Lock()
		s.infoCache.seedLoaded = false
		s.infoCacheMu.Unlock()
		s.logSeedWarningOnce(worldDir, primaryStatErr)
		return ""
	}
	fallbackStamp, fallbackStatErr := statFileStamp(root, filepath.Join(relWorldDir, "level.dat_old"))
	if fallbackStatErr != nil {
		s.infoCacheMu.Lock()
		s.infoCache.seedLoaded = false
		s.infoCacheMu.Unlock()
		s.logSeedWarningOnce(worldDir, fallbackStatErr)
		return ""
	}
	if !primaryStamp.exists && !fallbackStamp.exists {
		s.infoCacheMu.Lock()
		s.infoCache.seedLoaded = false
		s.infoCache.lastSeedWarnKey = ""
		s.infoCacheMu.Unlock()
		return ""
	}

	s.infoCacheMu.Lock()
	if s.infoCache.seedLoaded &&
		s.infoCache.seedWorldDir == relWorldDir &&
		s.infoCache.seedPrimaryStamp.equal(primaryStamp) &&
		s.infoCache.seedFallbackStamp.equal(fallbackStamp) {
		cached := s.infoCache.seedValue
		s.infoCacheMu.Unlock()
		return cached
	}
	s.infoCacheMu.Unlock()

	seed, err := config.ReadWorldSeed(cleanAppDir, relWorldDir)
	seedStr := ""
	switch {
	case err == nil:
		seedStr = strconv.FormatInt(seed, 10)
		s.infoCacheMu.Lock()
		s.infoCache.lastSeedWarnKey = ""
		s.infoCacheMu.Unlock()
	case errors.Is(err, os.ErrNotExist), errors.Is(err, config.ErrSeedNotFound):
		s.infoCacheMu.Lock()
		s.infoCache.lastSeedWarnKey = ""
		s.infoCacheMu.Unlock()
	default:
		s.logSeedWarningOnce(worldDir, err)
	}

	s.infoCacheMu.Lock()
	s.infoCache.seedLoaded = true
	s.infoCache.seedWorldDir = relWorldDir
	s.infoCache.seedPrimaryStamp = primaryStamp
	s.infoCache.seedFallbackStamp = fallbackStamp
	s.infoCache.seedValue = seedStr
	s.infoCacheMu.Unlock()
	return seedStr
}

func (s *Server) logSeedWarningOnce(worldDir string, err error) {
	warnKey := worldDir + "|" + err.Error()
	s.infoCacheMu.Lock()
	if s.infoCache.lastSeedWarnKey == warnKey {
		s.infoCacheMu.Unlock()
		return
	}
	s.infoCache.lastSeedWarnKey = warnKey
	s.infoCacheMu.Unlock()
	s.logger.Warn("Failed to read world seed", "worldDir", worldDir, "err", err)
}

func formatGameMode(mode string) string {
	trimmed := strings.TrimSpace(mode)
	switch strings.ToLower(trimmed) {
	case "":
		return ""
	case "0", "survival":
		return "Survival"
	case "1", "creative":
		return "Creative"
	case "2", "adventure":
		return "Adventure"
	case "6", "spectator":
		return "Spectator"
	default:
		runes := []rune(strings.ToLower(trimmed))
		runes[0] = unicode.ToUpper(runes[0])
		return string(runes)
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	tmpl := template.Must(template.New("index").Parse(htmlTemplate))
	if err := tmpl.Execute(w, nil); err != nil {
		http.Error(w, "failed to render page", http.StatusInternalServerError)
	}
}

const htmlTemplate = `
<!DOCTYPE html>
<html>
<head>
    <title>Minecraft Server Output</title>
    <style>
        body {
            font-family: monospace;
            background: #1e1e1e;
            color: #d4d4d4;
            padding: 20px;
        }
        #top-bar {
            display: flex;
            align-items: center;
            justify-content: space-between;
            margin-bottom: 10px;
        }
        #output {
            white-space: pre-wrap;
            padding: 10px;
            background: #2d2d2d;
            border-radius: 5px;
            margin-bottom: 20px;
            height: 400px;
            overflow-y: auto;
        }
        .stdout { color: #6A9955; }
        .stderr { color: #F44747; }
        .disconnected { color: #F44747; font-style: italic; }
        #input-container {
            display: flex;
            gap: 10px;
        }
        #command-input {
            flex-grow: 1;
            padding: 8px;
            background: #2d2d2d;
            border: 1px solid #3d3d3d;
            border-radius: 4px;
            color: #d4d4d4;
            font-family: monospace;
        }
        button {
            padding: 8px 16px;
            background: #0e639c;
            border: none;
            border-radius: 4px;
            color: white;
            cursor: pointer;
        }
        button:hover {
            background: #1177bb;
        }
        .status {
            padding: 5px 10px;
            border-radius: 4px;
            font-size: 12px;
            color: #ffffff;
            font-weight: bold;
            min-width: 90px;
            text-align: center;
        }
        .status.connected { background: #6A9955; }
        .status.disconnected { background: #F44747; }
        #server-info {
            display: grid;
            grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
            gap: 10px;
            margin-bottom: 16px;
        }
        #server-info.hidden {
            display: none;
        }
        .info-card {
            background: #2d2d2d;
            border: 1px solid #3d3d3d;
            border-radius: 5px;
            padding: 10px 12px;
        }
        .info-label {
            font-size: 11px;
            text-transform: uppercase;
            letter-spacing: 0.05em;
            color: #9e9e9e;
            margin-bottom: 4px;
        }
        .info-value {
            font-size: 14px;
            font-weight: bold;
            color: #d4d4d4;
            word-break: break-word;
        }
        .info-value-seed {
            user-select: all;
            word-break: break-all;
        }
    </style>
    <script>
        let ws;
        let reconnectAttempts = 0;
        const maxReconnectAttempts = 5;
        let isLoggingOut = false;
        let infoPollTimer = null;
        let infoRefreshTimer = null;
        const infoRefreshKeywords = [
            'Player connected:',
            'Player disconnected:',
            'players online:',
            'Server started',
            'Opening level',
            'Level Name:',
            'Game mode:',
            'default game mode'
        ];

        function renderServerInfo(info) {
            document.getElementById('info-server-name').textContent = info.serverName || '—';
            document.getElementById('info-level-name').textContent = info.levelName || '—';
            document.getElementById('info-game-mode').textContent = info.gameMode || '—';
            document.getElementById('info-players').textContent = info.playersOnline + ' / ' + info.maxPlayers;
            document.getElementById('info-world-seed').textContent = info.worldSeed || 'Unavailable';
            document.getElementById('server-info').classList.remove('hidden');
        }

        function stopInfoPolling() {
            if (infoPollTimer !== null) {
                clearInterval(infoPollTimer);
                infoPollTimer = null;
            }
            if (infoRefreshTimer !== null) {
                clearTimeout(infoRefreshTimer);
                infoRefreshTimer = null;
            }
        }

        function clearServerInfo() {
            stopInfoPolling();
            document.getElementById('server-info').classList.add('hidden');
            document.getElementById('info-server-name').textContent = '';
            document.getElementById('info-level-name').textContent = '';
            document.getElementById('info-game-mode').textContent = '';
            document.getElementById('info-players').textContent = '';
            document.getElementById('info-world-seed').textContent = '';
        }

        function fetchServerInfo() {
            const authKey = localStorage.getItem('authKey');
            if (!authKey || isLoggingOut) {
                return;
            }

            fetch('/api/info', {
                headers: { 'X-Auth-Key': authKey }
            }).then(function(response) {
                if (response.status === 401) {
                    clearServerInfo();
                    return null;
                }
                if (!response.ok) {
                    return null;
                }
                return response.json();
            }).then(function(data) {
                if (data && !isLoggingOut) {
                    renderServerInfo(data);
                }
            }).catch(function(error) {
                console.error('Failed to fetch server info:', error);
            });
        }

        function startInfoPolling() {
            stopInfoPolling();
            infoPollTimer = setInterval(fetchServerInfo, 5000);
        }

        function scheduleServerInfoRefresh() {
            if (infoRefreshTimer !== null) {
                clearTimeout(infoRefreshTimer);
            }
            infoRefreshTimer = setTimeout(function() {
                infoRefreshTimer = null;
                fetchServerInfo();
            }, 150);
        }

        function shouldRefreshServerInfo(line) {
            return infoRefreshKeywords.some(function(keyword) {
                return line.indexOf(keyword) !== -1;
            });
        }

        function setInputEnabled(enabled) {
            document.getElementById('command-input').disabled = !enabled;
            document.getElementById('send-button').disabled = !enabled;
        }

        function updateAuthButton() {
            const button = document.getElementById('auth-button');
            const isConnected = ws && ws.readyState === WebSocket.OPEN;

            if (isConnected) {
                button.textContent = 'Logout';
                button.onclick = logout;
                return;
            }

            button.textContent = 'Login';
            button.onclick = login;
        }

        function connect() {
            if (isLoggingOut) {
                return;
            }

            const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
            let authKey = localStorage.getItem('authKey');
            if (!authKey) {
                authKey = prompt('Please enter your authentication key:');
                if (authKey) {
                    localStorage.setItem('authKey', authKey);
                } else {
                    console.error('Authentication key is required');
                    return;
                }
            }
            
            // Add auth key as a query parameter
            const wsUrl = new URL(protocol + '//' + window.location.host + '/ws');
            wsUrl.searchParams.append('auth', authKey);
            ws = new WebSocket(wsUrl.toString());

            ws.onopen = function() {
                console.log('Connected to server');
                const status = document.getElementById('status');
                status.textContent = 'Connected';
                status.className = 'status connected';
                reconnectAttempts = 0;
                setInputEnabled(true);
                updateAuthButton();
                fetchServerInfo();
                startInfoPolling();
            };

            ws.onclose = function(event) {
                console.log('Disconnected from server:', event.code);
                if (isLoggingOut) {
                    return;
                }

                stopInfoPolling();
                const status = document.getElementById('status');
                status.textContent = 'Disconnected';
                status.className = 'status disconnected';
                setInputEnabled(false);
                updateAuthButton();

                // Check if it was an auth error (code 1008 is policy violation)
                if (event.code === 1008) {
                    localStorage.removeItem('authKey'); // Clear invalid key
                    clearServerInfo();
                    updateAuthButton();
                    const output = document.getElementById('output');
                    output.innerHTML +=
                        '<div class="disconnected">Authentication failed. ' +
                        'Please refresh the page to try again.</div>';
                } else if (reconnectAttempts < maxReconnectAttempts) {
                    reconnectAttempts++;
                    setTimeout(connect, 1000 * reconnectAttempts);
                } else {
                    const output = document.getElementById('output');
                    output.innerHTML +=
                        '<div class="disconnected">Connection lost. ' +
                        'Please refresh the page to reconnect.</div>';
                }
            };

            ws.onmessage = function(event) {
                const line = event.data;
                const output = document.getElementById('output');
                const div = document.createElement('div');
                div.className = line.startsWith('[ERR]') ? 'stderr' : 'stdout';
                div.textContent = line;
                output.appendChild(div);
                output.scrollTop = output.scrollHeight;
                if (shouldRefreshServerInfo(line)) {
                    scheduleServerInfoRefresh();
                }
            };

            ws.onerror = function(error) {
                console.error('WebSocket error:', error);
            };
        }

        function sendCommand() {
            const input = document.getElementById('command-input');
            const command = input.value;
            if (command.trim() === '' || !ws || ws.readyState !== WebSocket.OPEN) return;

            ws.send(command);
            input.value = '';
        }

        function logout() {
            isLoggingOut = true;
            updateAuthButton();
            localStorage.removeItem('authKey');
            reconnectAttempts = maxReconnectAttempts;
            setInputEnabled(false);

            if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING)) {
                ws.close(1000, 'logout');
            }

            const status = document.getElementById('status');
            status.textContent = 'Disconnected';
            status.className = 'status disconnected';

            const output = document.getElementById('output');
            output.textContent = '';
            clearServerInfo();
        }

        function login() {
            isLoggingOut = false;
            reconnectAttempts = 0;
            connect();
        }

        document.addEventListener('DOMContentLoaded', function() {
            const input = document.getElementById('command-input');
            input.addEventListener('keypress', function(e) {
                if (e.key === 'Enter') {
                    e.preventDefault();
                    sendCommand();
                }
            });
            setInputEnabled(false);
            updateAuthButton();
            connect();
        });
    </script>
</head>
<body>
    <div id="top-bar">
        <div id="status" class="status disconnected">Disconnected</div>
        <button id="auth-button" onclick="login()">Login</button>
    </div>
    <h1>Minecraft Server Output</h1>
    <div id="server-info" class="hidden">
        <div class="info-card">
            <div class="info-label">Server Name</div>
            <div id="info-server-name" class="info-value"></div>
        </div>
        <div class="info-card">
            <div class="info-label">Level Name</div>
            <div id="info-level-name" class="info-value"></div>
        </div>
        <div class="info-card">
            <div class="info-label">Game Mode</div>
            <div id="info-game-mode" class="info-value"></div>
        </div>
        <div class="info-card">
            <div class="info-label">Players</div>
            <div id="info-players" class="info-value"></div>
        </div>
        <div class="info-card">
            <div class="info-label">World Seed</div>
            <div id="info-world-seed" class="info-value info-value-seed"></div>
        </div>
    </div>
    <div id="output"></div>
    <div id="input-container">
        <input type="text" id="command-input" placeholder="Type a command and press Enter">
        <button id="send-button" onclick="sendCommand()">Send</button>
    </div>
</body>
</html>
`
