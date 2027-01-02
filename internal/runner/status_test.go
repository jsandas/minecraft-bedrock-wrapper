package runner

import "testing"

func TestParseOutputLine(t *testing.T) {
	t.Parallel()

	t.Run("parses startup metadata", func(t *testing.T) {
		t.Parallel()
		r := New("echo")
		r.parseOutputLine("[2025-07-15 03:35:30:559 INFO] Level Name: test_server")
		r.parseOutputLine("[2025-07-15 03:35:30:562 INFO] Game mode: 1 Creative")
		r.parseOutputLine("[2025-07-15 03:35:31:055 INFO] Opening level 'worlds/test_server/db'")

		got := r.RuntimeInfo()
		if got.LevelName != "test_server" {
			t.Errorf("LevelName = %q; want %q", got.LevelName, "test_server")
		}
		if got.GameMode != "Creative" {
			t.Errorf("GameMode = %q; want %q", got.GameMode, "Creative")
		}
		if got.WorldDir != "worlds/test_server" {
			t.Errorf("WorldDir = %q; want %q", got.WorldDir, "worlds/test_server")
		}
	})

	t.Run("tracks player connect and disconnect with deduplication", func(t *testing.T) {
		t.Parallel()
		r := New("echo")
		r.parseOutputLine("[2025-07-15 03:40:01:000 INFO] Player connected: Steve Smith, xuid: 1001")
		r.parseOutputLine("[2025-07-15 03:40:02:000 INFO] Player connected: Steve Smith, xuid: 1001")
		r.parseOutputLine("[2025-07-15 03:40:03:000 INFO] Player connected: Alex, xuid: 1002, pfid: abc123")
		r.parseOutputLine("[2025-07-15 03:40:04:000 INFO] Player connected: Guest Player")

		if got := r.RuntimeInfo().PlayersOnline; got != 3 {
			t.Fatalf("PlayersOnline = %d; want 3", got)
		}

		r.parseOutputLine("[2025-07-15 03:41:00:000 INFO] Player disconnected: Alex, xuid: 1002, pfid: abc123")
		r.parseOutputLine("[2025-07-15 03:41:01:000 INFO] Player disconnected: Alex, xuid: 1002, pfid: abc123")
		if got := r.RuntimeInfo().PlayersOnline; got != 2 {
			t.Fatalf("PlayersOnline = %d; want 2", got)
		}

		r.parseOutputLine("[2025-07-15 03:41:02:000 INFO] Player disconnected: Steve Smith, xuid: 1001")
		r.parseOutputLine("[2025-07-15 03:41:03:000 INFO] Player disconnected: Guest Player")
		if got := r.RuntimeInfo().PlayersOnline; got != 0 {
			t.Fatalf("PlayersOnline = %d; want 0", got)
		}
	})

	t.Run("handles list output and disconnect after resync", func(t *testing.T) {
		t.Parallel()
		r := New("echo")
		r.parseOutputLine("There are 2/12 players online:")

		got := r.RuntimeInfo()
		if got.PlayersOnline != 2 || got.MaxPlayers != 12 {
			t.Fatalf("got %d/%d; want 2/12", got.PlayersOnline, got.MaxPlayers)
		}

		// Disconnect for a player not in onlinePlayers decrements toward len(onlinePlayers).
		r.parseOutputLine("Player disconnected: Unknown, xuid: 9999")
		if got := r.RuntimeInfo().PlayersOnline; got != 1 {
			t.Fatalf("PlayersOnline = %d; want 1", got)
		}

		// list reporting 0/12 clears tracked players.
		r.parseOutputLine("Player connected: Bob, xuid: 2002")
		r.parseOutputLine("There are 0/12 players online:")
		if got := r.RuntimeInfo().PlayersOnline; got != 0 {
			t.Fatalf("PlayersOnline = %d; want 0", got)
		}
		// Duplicate disconnect after clear must not underflow.
		r.parseOutputLine("Player disconnected: Bob, xuid: 2002")
		if got := r.RuntimeInfo().PlayersOnline; got != 0 {
			t.Fatalf("PlayersOnline = %d; want 0", got)
		}
	})

	t.Run("parses defaultgamemode output", func(t *testing.T) {
		t.Parallel()
		r := New("echo")
		r.parseOutputLine("Set the default game mode to Survival")
		if got := r.RuntimeInfo().GameMode; got != "Survival" {
			t.Fatalf("GameMode = %q; want %q", got, "Survival")
		}

		r.parseOutputLine("The world's default game mode is now Adventure")
		if got := r.RuntimeInfo().GameMode; got != "Adventure" {
			t.Fatalf("GameMode = %q; want %q", got, "Adventure")
		}
	})

	t.Run("rejects false positives in chat, errors, and non-prefixed text", func(t *testing.T) {
		t.Parallel()
		r := New("echo")
		r.parseOutputLine("[CHAT] Steve: Player connected: Foo")
		r.parseOutputLine("[2025-07-15 03:40:01:000 INFO] <Steve> Player connected: Foo")
		r.parseOutputLine("[2025-07-15 03:40:01:000 INFO] [CHAT] Steve: Player connected: Foo")
		r.parseOutputLine("[ERR] Player connected: Fake")
		r.parseOutputLine("Some prefix Level Name: bogus")

		got := r.RuntimeInfo()
		if got.PlayersOnline != 0 {
			t.Errorf("PlayersOnline = %d; want 0", got.PlayersOnline)
		}
		if got.LevelName != "" {
			t.Errorf("LevelName = %q; want empty", got.LevelName)
		}
	})

	t.Run("resyncs player set from list follow-up names", func(t *testing.T) {
		t.Parallel()
		r := New("echo")
		r.parseOutputLine("There are 2/10 players online:")
		r.parseOutputLine("Steve, Alex")

		got := r.RuntimeInfo()
		if got.PlayersOnline != 2 || got.MaxPlayers != 10 {
			t.Fatalf("got %d/%d; want 2/10", got.PlayersOnline, got.MaxPlayers)
		}

		// Disconnect Steve by xuid removes the name-keyed entry cleanly.
		r.parseOutputLine("[2025-07-15 03:45:00:000 INFO] Player disconnected: Steve, xuid: 1001")
		if got := r.RuntimeInfo().PlayersOnline; got != 1 {
			t.Fatalf("after Steve disconnect, PlayersOnline = %d; want 1", got)
		}

		// Duplicate disconnect must not decrement further.
		r.parseOutputLine("[2025-07-15 03:45:01:000 INFO] Player disconnected: Steve, xuid: 1001")
		if got := r.RuntimeInfo().PlayersOnline; got != 1 {
			t.Fatalf("after duplicate Steve disconnect, PlayersOnline = %d; want 1", got)
		}

		// Connect Alex with xuid upgrades name:Alex -> xuid:1002 without double-counting.
		r.parseOutputLine("[2025-07-15 03:45:02:000 INFO] Player connected: Alex, xuid: 1002")
		if got := r.RuntimeInfo().PlayersOnline; got != 1 {
			t.Fatalf("after Alex xuid connect, PlayersOnline = %d; want 1", got)
		}
	})
}
