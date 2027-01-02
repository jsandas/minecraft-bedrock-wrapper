package runner

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	listPlayersRegexp = regexp.MustCompile(`There are (\d+)/(\d+) players online:`)
	openingLevelReg   = regexp.MustCompile(`Opening level '([^']+)'`)
	defaultModeRegex1 = regexp.MustCompile(`Set the default game mode to ([A-Za-z]+)`)
	defaultModeRegex2 = regexp.MustCompile(`The world's default game mode is now ([A-Za-z]+)`)
)

// RuntimeInfo holds live metadata parsed from the Bedrock server's stdout.
type RuntimeInfo struct {
	LevelName     string
	GameMode      string
	WorldDir      string
	PlayersOnline int
	MaxPlayers    int
}

// RuntimeInfo returns a snapshot of the parsed runtime metadata.
func (r *Runner) RuntimeInfo() RuntimeInfo {
	r.infoMu.RLock()
	defer r.infoMu.RUnlock()
	return r.runtimeInfo
}

func (r *Runner) parseOutputLine(line string) {
	if val, ok := extractAfterMarker(line, "Level Name:"); ok {
		if levelName := strings.TrimSpace(val); levelName != "" {
			r.infoMu.Lock()
			r.runtimeInfo.LevelName = levelName
			r.infoMu.Unlock()
		}
		return
	}

	if val, ok := extractAfterMarker(line, "Game mode:"); ok {
		if mode := parseGameModeValue(val); mode != "" {
			r.infoMu.Lock()
			r.runtimeInfo.GameMode = mode
			r.infoMu.Unlock()
		}
		return
	}

	if mode := extractDefaultGameMode(line); mode != "" {
		r.infoMu.Lock()
		r.runtimeInfo.GameMode = mode
		r.infoMu.Unlock()
		return
	}

	if matches := openingLevelReg.FindStringSubmatch(line); len(matches) == 2 {
		worldDir := trimTrailingDBDir(strings.TrimSpace(matches[1]))
		if worldDir != "" {
			r.infoMu.Lock()
			r.runtimeInfo.WorldDir = worldDir
			r.infoMu.Unlock()
		}
		return
	}

	if rest, ok := extractAfterMarker(line, "Player connected:"); ok {
		if key := extractPlayerKey(rest); key != "" {
			r.infoMu.Lock()
			if r.onlinePlayers == nil {
				r.onlinePlayers = make(map[string]struct{})
			}
			if _, exists := r.onlinePlayers[key]; !exists {
				r.onlinePlayers[key] = struct{}{}
				r.runtimeInfo.PlayersOnline++
			}
			r.infoMu.Unlock()
		}
		return
	}

	if rest, ok := extractAfterMarker(line, "Player disconnected:"); ok {
		if key := extractPlayerKey(rest); key != "" {
			r.infoMu.Lock()
			if r.onlinePlayers == nil {
				r.onlinePlayers = make(map[string]struct{})
			}
			if _, exists := r.onlinePlayers[key]; exists {
				delete(r.onlinePlayers, key)
				if r.runtimeInfo.PlayersOnline > 0 {
					r.runtimeInfo.PlayersOnline--
				}
			} else if r.runtimeInfo.PlayersOnline > len(r.onlinePlayers) {
				r.runtimeInfo.PlayersOnline--
			}
			r.infoMu.Unlock()
		}
		return
	}

	if matches := listPlayersRegexp.FindStringSubmatch(line); len(matches) == 3 {
		online, onlineErr := strconv.Atoi(matches[1])
		maxPlayers, maxErr := strconv.Atoi(matches[2])
		if onlineErr == nil && maxErr == nil {
			r.infoMu.Lock()
			r.runtimeInfo.PlayersOnline = online
			r.runtimeInfo.MaxPlayers = maxPlayers
			if online == 0 {
				clear(r.onlinePlayers)
			}
			r.infoMu.Unlock()
		}
	}
}

func extractAfterMarker(line, marker string) (string, bool) {
	_, after, ok := strings.Cut(line, marker)
	if !ok {
		return "", false
	}
	return after, true
}

func parseGameModeValue(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	fields := strings.Fields(trimmed)
	if len(fields) >= 2 {
		if _, err := strconv.Atoi(fields[0]); err == nil {
			return strings.Join(fields[1:], " ")
		}
	}
	return trimmed
}

func extractDefaultGameMode(line string) string {
	if matches := defaultModeRegex1.FindStringSubmatch(line); len(matches) == 2 {
		return matches[1]
	}
	if matches := defaultModeRegex2.FindStringSubmatch(line); len(matches) == 2 {
		return matches[1]
	}
	return ""
}

func trimTrailingDBDir(path string) string {
	cleaned := strings.TrimRight(path, `/\`)
	if strings.HasSuffix(cleaned, "/db") || strings.HasSuffix(cleaned, `\db`) {
		return strings.TrimRight(cleaned[:len(cleaned)-3], `/\`)
	}
	return cleaned
}

func extractPlayerKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}

	lower := strings.ToLower(trimmed)
	if idx := strings.Index(lower, ", xuid:"); idx >= 0 {
		name := strings.TrimSpace(trimmed[:idx])
		xuidPart := trimmed[idx+len(", xuid:"):]
		xuid, _, _ := strings.Cut(xuidPart, ",")
		xuid = strings.TrimSpace(xuid)
		if xuid != "" {
			return "xuid:" + xuid
		}
		if name != "" {
			return "name:" + name
		}
		return ""
	}

	name, _, _ := strings.Cut(trimmed, ",")
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	return "name:" + name
}
