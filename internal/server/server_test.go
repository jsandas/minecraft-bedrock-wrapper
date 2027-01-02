package server

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/jsandas/bedrock-server/internal/runner"
)

func TestHandleLiveness(t *testing.T) {
	// Create a server with a real runner instance
	r := runner.New("echo", "test")
	srv := &Server{
		runner:      r,
		connections: make(map[*websocket.Conn]bool),
		authKey:     "test-key",
		logger:      slog.New(slog.DiscardHandler),
	}

	// Create a test request
	req, err := http.NewRequest(http.MethodGet, "/health/live", nil)
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}

	// Create a ResponseRecorder to record the response
	rr := httptest.NewRecorder()

	// Call the handler
	srv.handleLiveness(rr, req)

	// Check the status code
	if status := rr.Code; status != http.StatusOK {
		t.Errorf("Handler returned status code %v, expected %v", status, http.StatusOK)
	}

	// Check the response body
	expected := `{"status":"alive"}`
	body, _ := io.ReadAll(rr.Body)
	if string(body) != expected {
		t.Errorf("Handler returned body %v, expected %v", string(body), expected)
	}

	// Check Content-Type header
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Handler returned Content-Type %v, expected application/json", ct)
	}
}

func TestHandleReadinessReady(t *testing.T) {
	// Create a server with a runner instance
	r := runner.New("echo", "test")
	// Simulate server being ready
	r.SetReady(true)

	srv := &Server{
		runner:      r,
		connections: make(map[*websocket.Conn]bool),
		authKey:     "test-key",
		logger:      slog.New(slog.DiscardHandler),
	}

	// Create a test request
	req, err := http.NewRequest(http.MethodGet, "/health/ready", nil)
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}

	// Create a ResponseRecorder to record the response
	rr := httptest.NewRecorder()

	// Call the handler
	srv.handleReadiness(rr, req)

	// Check the status code
	if status := rr.Code; status != http.StatusOK {
		t.Errorf("Handler returned status code %v, expected %v", status, http.StatusOK)
	}

	// Check the response body
	expected := `{"status":"ready"}`
	body, _ := io.ReadAll(rr.Body)
	if string(body) != expected {
		t.Errorf("Handler returned body %v, expected %v", string(body), expected)
	}
}

func TestHandleReadinessNotReady(t *testing.T) {
	// Create a server with a not-ready runner
	r := runner.New("echo", "test")

	srv := &Server{
		runner:      r,
		connections: make(map[*websocket.Conn]bool),
		authKey:     "test-key",
		logger:      slog.New(slog.DiscardHandler),
	}

	// Create a test request
	req, err := http.NewRequest(http.MethodGet, "/health/ready", nil)
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}

	// Create a ResponseRecorder to record the response
	rr := httptest.NewRecorder()

	// Call the handler
	srv.handleReadiness(rr, req)

	// Check the status code
	if status := rr.Code; status != http.StatusServiceUnavailable {
		t.Errorf("Handler returned status code %v, expected %v", status, http.StatusServiceUnavailable)
	}

	// Check the response body
	expected := `{"status":"not_ready"}`
	body, _ := io.ReadAll(rr.Body)
	if string(body) != expected {
		t.Errorf("Handler returned body %v, expected %v", string(body), expected)
	}
}

func TestHandleIndexIncludesAuthButtonBehavior(t *testing.T) {
	r := runner.New("echo", "test")
	srv := &Server{
		runner:      r,
		connections: make(map[*websocket.Conn]bool),
		authKey:     "test-key",
		logger:      slog.New(slog.DiscardHandler),
	}

	req, err := http.NewRequest(http.MethodGet, "/", nil)
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}

	rr := httptest.NewRecorder()
	srv.handleIndex(rr, req)

	if status := rr.Code; status != http.StatusOK {
		t.Fatalf("Handler returned status code %v, expected %v", status, http.StatusOK)
	}

	body := rr.Body.String()
	if !strings.Contains(body, `id="auth-button"`) {
		t.Errorf("Expected index page to include auth button")
	}
	if !strings.Contains(body, "function logout()") {
		t.Errorf("Expected index page to include logout function")
	}
	if !strings.Contains(body, "function login()") {
		t.Errorf("Expected index page to include login function")
	}
	if !strings.Contains(body, "function updateAuthButton()") {
		t.Errorf("Expected index page to include auth button update function")
	}
	if !strings.Contains(body, "output.textContent = '';") {
		t.Errorf("Expected index page to clear output on logout")
	}
	for _, marker := range []string{
		`id="server-info"`,
		`id="info-server-name"`,
		`id="info-level-name"`,
		`id="info-game-mode"`,
		`id="info-players"`,
		`id="info-world-seed"`,
		"function fetchServerInfo()",
		"function clearServerInfo()",
	} {
		if !strings.Contains(body, marker) {
			t.Errorf("Expected index page to include %q", marker)
		}
	}
}

func TestHandleInfo(t *testing.T) {
	const wantSeed = int64(-7640486809104763367)

	workDir := t.TempDir()
	props := "server-name=My SMP\ngamemode=creative\nlevel-name=my_world\nmax-players=15\nlevel-seed=fallback-seed\n"
	if err := os.WriteFile(filepath.Join(workDir, "server.properties"), []byte(props), 0o600); err != nil {
		t.Fatal(err)
	}
	worldDir := filepath.Join(workDir, "worlds", "my_world")
	if err := os.MkdirAll(worldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worldDir, "level.dat"), makeTestLevelDat(wantSeed), 0o600); err != nil {
		t.Fatal(err)
	}

	r := runner.New("echo", "test")
	srv := New(Config{
		Runner:  r,
		AuthKey: "test-key",
		WorkDir: workDir,
		Logger:  slog.New(slog.DiscardHandler),
	})
	handler := srv.authMiddleware(srv.handleInfo)

	t.Run("rejects missing auth key", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/info", nil)
		rr := httptest.NewRecorder()
		handler(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d; want %d", rr.Code, http.StatusUnauthorized)
		}
	})

	t.Run("rejects wrong auth key", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/info", nil)
		req.Header.Set("X-Auth-Key", "wrong")
		rr := httptest.NewRecorder()
		handler(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d; want %d", rr.Code, http.StatusUnauthorized)
		}
	})

	t.Run("rejects non-GET method", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/info", nil)
		req.Header.Set("X-Auth-Key", "test-key")
		rr := httptest.NewRecorder()
		handler(rr, req)
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d; want %d", rr.Code, http.StatusMethodNotAllowed)
		}
	})

	t.Run("returns server info with X-Auth-Key header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/info", nil)
		req.Header.Set("X-Auth-Key", "test-key")
		rr := httptest.NewRecorder()
		handler(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d; want %d", rr.Code, http.StatusOK)
		}
		if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q; want application/json", ct)
		}

		var got Info
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if got.ServerName != "My SMP" || got.GameMode != "Creative" || got.LevelName != "my_world" {
			t.Errorf("unexpected metadata: %+v", got)
		}
		if got.WorldSeed != "-7640486809104763367" {
			t.Errorf("WorldSeed = %q; want %q", got.WorldSeed, "-7640486809104763367")
		}
		if got.PlayersOnline != 0 || got.MaxPlayers != 15 {
			t.Errorf("players = %d/%d; want 0/15", got.PlayersOnline, got.MaxPlayers)
		}
	})

	t.Run("rejects auth query parameter", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/info?auth=test-key", nil)
		rr := httptest.NewRecorder()
		handler(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d; want %d", rr.Code, http.StatusUnauthorized)
		}
	})

	t.Run("falls back to level-seed when level.dat missing", func(t *testing.T) {
		fallbackDir := t.TempDir()
		fallbackProps := "server-name=Fallback\nlevel-name=no_world\nlevel-seed=987654\n"
		if err := os.WriteFile(filepath.Join(fallbackDir, "server.properties"), []byte(fallbackProps), 0o600); err != nil {
			t.Fatal(err)
		}
		s := New(Config{Runner: runner.New("echo"), AuthKey: "test-key", WorkDir: fallbackDir})
		got := s.collectInfo()
		if got.WorldSeed != "987654" {
			t.Errorf("WorldSeed = %q; want %q", got.WorldSeed, "987654")
		}
	})

	t.Run("handles empty WorkDir", func(t *testing.T) {
		s := New(Config{Runner: runner.New("echo"), AuthKey: "test-key"})
		got := s.collectInfo()
		if got.ServerName != "Dedicated Server" || got.GameMode != "Survival" || got.MaxPlayers != 10 {
			t.Errorf("unexpected defaults: %+v", got)
		}
		if got.WorldSeed != "" {
			t.Errorf("WorldSeed = %q; want empty", got.WorldSeed)
		}
	})
}

func TestWSAuthMiddlewareAllowsQueryParam(t *testing.T) {
	srv := New(Config{Runner: runner.New("echo"), AuthKey: "test-key"})
	handler := srv.wsAuthMiddleware(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/ws?auth=test-key", nil)
	rr := httptest.NewRecorder()
	handler(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d; want %d", rr.Code, http.StatusOK)
	}
}

func TestFormatGameMode(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
	}{
		{"0", "Survival"},
		{"survival", "Survival"},
		{"1", "Creative"},
		{"CREATIVE", "Creative"},
		{"2", "Adventure"},
		{"adventure", "Adventure"},
		{"6", "Spectator"},
		{"spectator", "Spectator"},
		{"hardcore", "Hardcore"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := formatGameMode(tc.in); got != tc.want {
			t.Errorf("formatGameMode(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}
}

func TestCollectInfoCachingAndWarningDedup(t *testing.T) {
	t.Run("caches seed and refreshes when level.dat changes", func(t *testing.T) {
		workDir := t.TempDir()
		props := "server-name=Cache Test\nlevel-name=w\n"
		if err := os.WriteFile(filepath.Join(workDir, "server.properties"), []byte(props), 0o600); err != nil {
			t.Fatal(err)
		}
		worldDir := filepath.Join(workDir, "worlds", "w")
		if err := os.MkdirAll(worldDir, 0o750); err != nil {
			t.Fatal(err)
		}
		levelDatPath := filepath.Join(worldDir, "level.dat")
		if err := os.WriteFile(levelDatPath, makeTestLevelDat(111), 0o600); err != nil {
			t.Fatal(err)
		}

		srv := New(Config{Runner: runner.New("echo"), AuthKey: "k", WorkDir: workDir})
		if got := srv.collectInfo().WorldSeed; got != "111" {
			t.Fatalf("first WorldSeed = %q; want 111", got)
		}

		// Update level.dat with a strictly newer mtime so stat detects the change.
		if err := os.WriteFile(levelDatPath, makeTestLevelDat(222), 0o600); err != nil {
			t.Fatal(err)
		}
		future := time.Now().Add(2 * time.Second)
		if err := os.Chtimes(levelDatPath, future, future); err != nil {
			t.Fatal(err)
		}

		if got := srv.collectInfo().WorldSeed; got != "222" {
			t.Fatalf("updated WorldSeed = %q; want 222", got)
		}
	})

	t.Run("deduplicates corrupt level.dat warnings and silences missing seed", func(t *testing.T) {
		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, "server.properties"), []byte("level-name=w\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		worldDir := filepath.Join(workDir, "worlds", "w")
		if err := os.MkdirAll(worldDir, 0o750); err != nil {
			t.Fatal(err)
		}
		levelDatPath := filepath.Join(worldDir, "level.dat")

		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		srv := New(Config{Runner: runner.New("echo"), AuthKey: "k", WorkDir: workDir, Logger: logger})

		// Missing level.dat: 0 warnings.
		_ = srv.collectInfo()
		_ = srv.collectInfo()
		if logBuf.Len() != 0 {
			t.Fatalf("expected 0 warnings for missing level.dat, got: %s", logBuf.String())
		}

		// Corrupt level.dat: only 1 warning across multiple polls.
		if err := os.WriteFile(levelDatPath, []byte("corrupt-data"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = srv.collectInfo()
		_ = srv.collectInfo()
		_ = srv.collectInfo()
		if count := strings.Count(logBuf.String(), "Failed to read world seed"); count != 1 {
			t.Fatalf("expected 1 warning for corrupt level.dat, got %d: %s", count, logBuf.String())
		}

		// Valid compound without RandomSeed: no new warnings.
		var payload bytes.Buffer
		payload.Write([]byte{10, 0, 0, 0})
		var noSeed bytes.Buffer
		var hdr [8]byte
		binary.LittleEndian.PutUint32(hdr[0:4], 10)
		binary.LittleEndian.PutUint32(hdr[4:8], uint32(payload.Len()))
		noSeed.Write(hdr[:])
		noSeed.Write(payload.Bytes())
		if err := os.WriteFile(levelDatPath, noSeed.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		future := time.Now().Add(2 * time.Second)
		if err := os.Chtimes(levelDatPath, future, future); err != nil {
			t.Fatal(err)
		}
		logBuf.Reset()
		_ = srv.collectInfo()
		_ = srv.collectInfo()
		if logBuf.Len() != 0 {
			t.Fatalf("expected 0 warnings for ErrSeedNotFound, got: %s", logBuf.String())
		}
	})

	t.Run("invalidates cache when level.dat_old changes under corrupt level.dat", func(t *testing.T) {
		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, "server.properties"), []byte("level-name=w\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		worldDir := filepath.Join(workDir, "worlds", "w")
		if err := os.MkdirAll(worldDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(worldDir, "level.dat"), []byte("corrupt-primary"), 0o600); err != nil {
			t.Fatal(err)
		}
		oldPath := filepath.Join(worldDir, "level.dat_old")
		if err := os.WriteFile(oldPath, makeTestLevelDat(333), 0o600); err != nil {
			t.Fatal(err)
		}

		srv := New(Config{Runner: runner.New("echo"), AuthKey: "k", WorkDir: workDir})
		if got := srv.collectInfo().WorldSeed; got != "333" {
			t.Fatalf("first fallback WorldSeed = %q; want 333", got)
		}

		if err := os.WriteFile(oldPath, makeTestLevelDat(444), 0o600); err != nil {
			t.Fatal(err)
		}
		future := time.Now().Add(2 * time.Second)
		if err := os.Chtimes(oldPath, future, future); err != nil {
			t.Fatal(err)
		}

		if got := srv.collectInfo().WorldSeed; got != "444" {
			t.Fatalf("updated fallback WorldSeed = %q; want 444", got)
		}
	})

	t.Run("logs warning when level.dat missing and level.dat_old corrupt", func(t *testing.T) {
		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, "server.properties"), []byte("level-name=w\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		worldDir := filepath.Join(workDir, "worlds", "w")
		if err := os.MkdirAll(worldDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(worldDir, "level.dat_old"), []byte("corrupt-old"), 0o600); err != nil {
			t.Fatal(err)
		}

		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		srv := New(Config{Runner: runner.New("echo"), AuthKey: "k", WorkDir: workDir, Logger: logger})

		if got := srv.collectInfo().WorldSeed; got != "" {
			t.Fatalf("WorldSeed = %q; want empty", got)
		}
		if count := strings.Count(logBuf.String(), "Failed to read world seed"); count != 1 {
			t.Fatalf("expected 1 warning for corrupt level.dat_old, got %d: %s", count, logBuf.String())
		}
	})
}

func makeTestLevelDat(seed int64) []byte {
	var payload bytes.Buffer
	payload.WriteByte(10)
	payload.Write([]byte{0, 0})
	payload.WriteByte(4)
	name := "RandomSeed"
	var nameLen [2]byte
	binary.LittleEndian.PutUint16(nameLen[:], uint16(len(name)))
	payload.Write(nameLen[:])
	payload.WriteString(name)
	var seedBuf [8]byte
	binary.LittleEndian.PutUint64(seedBuf[:], uint64(seed))
	payload.Write(seedBuf[:])
	payload.WriteByte(0)

	var out bytes.Buffer
	var hdr [8]byte
	binary.LittleEndian.PutUint32(hdr[0:4], 10)
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(payload.Len()))
	out.Write(hdr[:])
	out.Write(payload.Bytes())
	return out.Bytes()
}
