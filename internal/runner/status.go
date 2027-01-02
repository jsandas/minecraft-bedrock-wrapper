package runner

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	infoPrefixRegexp  = regexp.MustCompile(`^\[(?:\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}(?:[:.]\d+)?\s+)?INFO\]\s*`)
	listPlayersRegexp = regexp.MustCompile(`^There are (\d+)/(\d+) players online:`)
	openingLevelReg   = regexp.MustCompile(`^Opening level '([^']+)'`)
	defaultModeRegex1 = regexp.MustCompile(`^Set the default game mode to ([A-Za-z]+)`)
	defaultModeRegex2 = regexp.MustCompile(`^The world's default game mode is now ([A-Za-z]+)`)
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
	body, ok := stripLogPrefix(line)
	if !ok {
		return
	}

	r.infoMu.Lock()
	expectingList := r.expectingListPlayers
	expectedCount := r.expectedListCount
	if expectingList {
		r.expectingListPlayers = false
	}
	r.infoMu.Unlock()

	if expectingList && !isKnownServerEvent(body) {
		if names, valid := parseListPlayerNames(body, expectedCount); valid {
			r.infoMu.Lock()
			r.reconcilePlayersFromList(names)
			r.infoMu.Unlock()
			return
		}
	}

	if val, matched := strings.CutPrefix(body, "Level Name:"); matched {
		if levelName := strings.TrimSpace(val); levelName != "" {
			r.infoMu.Lock()
			r.runtimeInfo.LevelName = levelName
			r.infoMu.Unlock()
		}
		return
	}

	if val, matched := strings.CutPrefix(body, "Game mode:"); matched {
		if mode := parseGameModeValue(val); mode != "" {
			r.infoMu.Lock()
			r.runtimeInfo.GameMode = mode
			r.infoMu.Unlock()
		}
		return
	}

	if mode := extractDefaultGameMode(body); mode != "" {
		r.infoMu.Lock()
		r.runtimeInfo.GameMode = mode
		r.infoMu.Unlock()
		return
	}

	if matches := openingLevelReg.FindStringSubmatch(body); len(matches) == 2 {
		worldDir := trimTrailingDBDir(strings.TrimSpace(matches[1]))
		if worldDir != "" {
			r.infoMu.Lock()
			r.runtimeInfo.WorldDir = worldDir
			r.infoMu.Unlock()
		}
		return
	}

	if rest, matched := strings.CutPrefix(body, "Player connected:"); matched {
		if key, name := extractPlayerIdentity(rest); key != "" {
			r.infoMu.Lock()
			r.ensureOnlinePlayersLocked()
			if strings.HasPrefix(key, "xuid:") && name != "" {
				nameKey := "name:" + name
				if _, hasNameKey := r.onlinePlayers[nameKey]; hasNameKey {
					delete(r.onlinePlayers, nameKey)
					r.onlinePlayers[key] = name
					r.infoMu.Unlock()
					return
				}
			}
			if _, exists := r.onlinePlayers[key]; !exists {
				r.onlinePlayers[key] = name
				r.runtimeInfo.PlayersOnline++
			}
			r.infoMu.Unlock()
		}
		return
	}

	if rest, matched := strings.CutPrefix(body, "Player disconnected:"); matched {
		if key, name := extractPlayerIdentity(rest); key != "" {
			r.infoMu.Lock()
			r.ensureOnlinePlayersLocked()
			nameKey := ""
			if name != "" {
				nameKey = "name:" + name
			}
			if _, exists := r.onlinePlayers[key]; exists {
				delete(r.onlinePlayers, key)
				if r.runtimeInfo.PlayersOnline > 0 {
					r.runtimeInfo.PlayersOnline--
				}
			} else if nameKey != "" && key != nameKey {
				if _, hasNameKey := r.onlinePlayers[nameKey]; hasNameKey {
					delete(r.onlinePlayers, nameKey)
					if r.runtimeInfo.PlayersOnline > 0 {
						r.runtimeInfo.PlayersOnline--
					}
				} else if r.runtimeInfo.PlayersOnline > len(r.onlinePlayers) {
					r.runtimeInfo.PlayersOnline--
				}
			} else if r.runtimeInfo.PlayersOnline > len(r.onlinePlayers) {
				r.runtimeInfo.PlayersOnline--
			}
			r.infoMu.Unlock()
		}
		return
	}

	if matches := listPlayersRegexp.FindStringSubmatch(body); len(matches) == 3 {
		online, onlineErr := strconv.Atoi(matches[1])
		maxPlayers, maxErr := strconv.Atoi(matches[2])
		if onlineErr == nil && maxErr == nil {
			r.infoMu.Lock()
			r.ensureOnlinePlayersLocked()
			r.runtimeInfo.PlayersOnline = online
			r.runtimeInfo.MaxPlayers = maxPlayers
			if online == 0 {
				clear(r.onlinePlayers)
				r.expectingListPlayers = false
				r.expectedListCount = 0
			} else {
				r.expectingListPlayers = true
				r.expectedListCount = online
			}
			r.infoMu.Unlock()
		}
	}
}

func (r *Runner) ensureOnlinePlayersLocked() {
	if r.onlinePlayers == nil {
		r.onlinePlayers = make(map[string]string)
	}
}

func (r *Runner) reconcilePlayersFromList(names []string) {
	r.ensureOnlinePlayersLocked()
	next := make(map[string]string, len(names))
	matched := make([]bool, len(names))

	for key, existingName := range r.onlinePlayers {
		for i, name := range names {
			if !matched[i] && existingName == name {
				next[key] = existingName
				matched[i] = true
				break
			}
		}
	}

	for i, name := range names {
		if !matched[i] {
			next["name:"+name] = name
		}
	}

	r.onlinePlayers = next
}

func stripLogPrefix(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", false
	}

	trimmed = strings.TrimPrefix(trimmed, "NO LOG FILE! - ")
	if loc := infoPrefixRegexp.FindStringIndex(trimmed); loc != nil {
		trimmed = strings.TrimSpace(trimmed[loc[1]:])
	}

	if trimmed == "" || strings.HasPrefix(trimmed, "[") {
		return "", false
	}

	return trimmed, true
}

func isKnownServerEvent(body string) bool {
	return strings.HasPrefix(body, "Level Name:") ||
		strings.HasPrefix(body, "Game mode:") ||
		strings.HasPrefix(body, "Player connected:") ||
		strings.HasPrefix(body, "Player disconnected:") ||
		openingLevelReg.MatchString(body) ||
		defaultModeRegex1.MatchString(body) ||
		defaultModeRegex2.MatchString(body) ||
		listPlayersRegexp.MatchString(body)
}

func parseListPlayerNames(body string, expectedCount int) ([]string, bool) {
	if expectedCount <= 0 {
		return nil, false
	}
	parts := strings.Split(body, ",")
	if len(parts) != expectedCount {
		return nil, false
	}
	names := make([]string, 0, len(parts))
	for _, part := range parts {
		name := strings.TrimSpace(part)
		if name == "" {
			return nil, false
		}
		names = append(names, name)
	}
	return names, true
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

func extractDefaultGameMode(body string) string {
	if matches := defaultModeRegex1.FindStringSubmatch(body); len(matches) == 2 {
		return matches[1]
	}
	if matches := defaultModeRegex2.FindStringSubmatch(body); len(matches) == 2 {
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

func extractPlayerIdentity(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}

	lower := strings.ToLower(trimmed)
	if idx := strings.Index(lower, ", xuid:"); idx >= 0 {
		name := strings.TrimSpace(trimmed[:idx])
		xuidPart := trimmed[idx+len(", xuid:"):]
		xuid, _, _ := strings.Cut(xuidPart, ",")
		xuid = strings.TrimSpace(xuid)
		if xuid != "" {
			return "xuid:" + xuid, name
		}
		if name != "" {
			return "name:" + name, name
		}
		return "", ""
	}

	name, _, _ := strings.Cut(trimmed, ",")
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ""
	}
	return "name:" + name, name
}
