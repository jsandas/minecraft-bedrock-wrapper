package config_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	configpkg "github.com/jsandas/bedrock-server/internal/config"
)

func buildLevelDat(t *testing.T, includeSeed bool, seed int64) []byte {
	t.Helper()
	var payload bytes.Buffer

	writeString := func(s string) {
		var lenBuf [2]byte
		binary.LittleEndian.PutUint16(lenBuf[:], uint16(len(s)))
		payload.Write(lenBuf[:])
		payload.WriteString(s)
	}
	writeI32 := func(v int32) {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], uint32(v))
		payload.Write(b[:])
	}
	writeI64 := func(v int64) {
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], uint64(v))
		payload.Write(b[:])
	}

	// Root TAG_Compound with empty name
	payload.WriteByte(10)
	writeString("")

	// TAG_Byte
	payload.WriteByte(1)
	writeString("BonusChest")
	payload.WriteByte(0)

	// TAG_String
	payload.WriteByte(8)
	writeString("LevelName")
	writeString("fixture_world")

	// TAG_Compound (nested) containing TAG_List and arrays
	payload.WriteByte(10)
	writeString("abilities")
	payload.WriteByte(1)
	writeString("fly")
	payload.WriteByte(1)
	payload.WriteByte(9) // TAG_List of TAG_Int
	writeString("nums")
	payload.WriteByte(3)
	writeI32(2)
	writeI32(10)
	writeI32(20)
	payload.WriteByte(7) // TAG_ByteArray
	writeString("bytes")
	writeI32(3)
	payload.Write([]byte{1, 2, 3})
	payload.WriteByte(11) // TAG_IntArray
	writeString("ints")
	writeI32(1)
	writeI32(42)
	payload.WriteByte(12) // TAG_LongArray
	writeString("longs")
	writeI32(1)
	writeI64(99)
	payload.WriteByte(0) // end nested compound

	// TAG_Int
	payload.WriteByte(3)
	writeString("Difficulty")
	writeI32(1)

	if includeSeed {
		payload.WriteByte(4) // TAG_Long
		writeString("RandomSeed")
		writeI64(seed)
	}

	payload.WriteByte(0) // end root compound

	var out bytes.Buffer
	var header [8]byte
	binary.LittleEndian.PutUint32(header[0:4], 10)
	binary.LittleEndian.PutUint32(header[4:8], uint32(payload.Len()))
	out.Write(header[:])
	out.Write(payload.Bytes())
	return out.Bytes()
}

func TestParseLevelDatSeed(t *testing.T) {
	t.Parallel()

	const wantSeed int64 = -7640486809104763367

	t.Run("extracts negative 64-bit seed", func(t *testing.T) {
		t.Parallel()
		data := buildLevelDat(t, true, wantSeed)
		got, err := configpkg.ParseLevelDatSeed(data)
		if err != nil {
			t.Fatalf("ParseLevelDatSeed() error = %v", err)
		}
		if got != wantSeed {
			t.Fatalf("ParseLevelDatSeed() = %d; want %d", got, wantSeed)
		}
	})

	t.Run("returns ErrSeedNotFound when absent", func(t *testing.T) {
		t.Parallel()
		data := buildLevelDat(t, false, 0)
		_, err := configpkg.ParseLevelDatSeed(data)
		if !errors.Is(err, configpkg.ErrSeedNotFound) {
			t.Fatalf("ParseLevelDatSeed() error = %v; want ErrSeedNotFound", err)
		}
	})

	t.Run("rejects short header", func(t *testing.T) {
		t.Parallel()
		if _, err := configpkg.ParseLevelDatSeed([]byte{1, 2, 3}); err == nil {
			t.Fatal("expected error for short header")
		}
	})

	t.Run("rejects truncated payload", func(t *testing.T) {
		t.Parallel()
		data := buildLevelDat(t, true, wantSeed)
		if _, err := configpkg.ParseLevelDatSeed(data[:len(data)-5]); err == nil {
			t.Fatal("expected error for truncated payload")
		}
	})

	t.Run("rejects negative list length", func(t *testing.T) {
		t.Parallel()
		var payload bytes.Buffer
		payload.WriteByte(10) // root compound
		payload.Write([]byte{0, 0})
		payload.WriteByte(9) // TAG_List
		payload.Write([]byte{1, 0, 'x'})
		payload.WriteByte(1) // elem type byte
		var neg [4]byte
		binary.LittleEndian.PutUint32(neg[:], uint32(^uint32(0))) // -1
		payload.Write(neg[:])
		payload.WriteByte(0)

		var data bytes.Buffer
		var hdr [8]byte
		binary.LittleEndian.PutUint32(hdr[0:4], 10)
		binary.LittleEndian.PutUint32(hdr[4:8], uint32(payload.Len()))
		data.Write(hdr[:])
		data.Write(payload.Bytes())

		if _, err := configpkg.ParseLevelDatSeed(data.Bytes()); err == nil {
			t.Fatal("expected error for negative list length")
		}
	})

	t.Run("rejects negative array length", func(t *testing.T) {
		t.Parallel()
		var payload bytes.Buffer
		payload.WriteByte(10) // root compound
		payload.Write([]byte{0, 0})
		payload.WriteByte(11) // TAG_IntArray
		payload.Write([]byte{1, 0, 'a'})
		var neg [4]byte
		binary.LittleEndian.PutUint32(neg[:], uint32(^uint32(4))) // -5
		payload.Write(neg[:])
		payload.WriteByte(0)

		var data bytes.Buffer
		var hdr [8]byte
		binary.LittleEndian.PutUint32(hdr[0:4], 10)
		binary.LittleEndian.PutUint32(hdr[4:8], uint32(payload.Len()))
		data.Write(hdr[:])
		data.Write(payload.Bytes())

		if _, err := configpkg.ParseLevelDatSeed(data.Bytes()); err == nil {
			t.Fatal("expected error for negative array length")
		}
	})
}

func TestReadWorldSeed(t *testing.T) {
	t.Parallel()

	const wantSeed int64 = -7640486809104763367

	t.Run("reads level.dat", func(t *testing.T) {
		t.Parallel()
		appDir := t.TempDir()
		worldDir := filepath.Join(appDir, "worlds", "test_world")
		if err := os.MkdirAll(worldDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(worldDir, "level.dat"), buildLevelDat(t, true, wantSeed), 0o600); err != nil {
			t.Fatal(err)
		}

		got, err := configpkg.ReadWorldSeed(appDir, "worlds/test_world")
		if err != nil {
			t.Fatalf("ReadWorldSeed() error = %v", err)
		}
		if got != wantSeed {
			t.Fatalf("ReadWorldSeed() = %d; want %d", got, wantSeed)
		}
	})

	t.Run("falls back to level.dat_old", func(t *testing.T) {
		t.Parallel()
		appDir := t.TempDir()
		worldDir := filepath.Join(appDir, "worlds", "test_world")
		if err := os.MkdirAll(worldDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(worldDir, "level.dat"), []byte("corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(worldDir, "level.dat_old"), buildLevelDat(t, true, wantSeed), 0o600); err != nil {
			t.Fatal(err)
		}

		got, err := configpkg.ReadWorldSeed(appDir, "worlds/test_world")
		if err != nil {
			t.Fatalf("ReadWorldSeed() error = %v", err)
		}
		if got != wantSeed {
			t.Fatalf("ReadWorldSeed() = %d; want %d", got, wantSeed)
		}
	})

	t.Run("missing world returns os.ErrNotExist", func(t *testing.T) {
		t.Parallel()
		_, err := configpkg.ReadWorldSeed(t.TempDir(), "worlds/missing")
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ReadWorldSeed() error = %v; want os.ErrNotExist", err)
		}
	})

	t.Run("missing level.dat with corrupt level.dat_old surfaces fallback error", func(t *testing.T) {
		t.Parallel()
		appDir := t.TempDir()
		worldDir := filepath.Join(appDir, "worlds", "corrupt_old")
		if err := os.MkdirAll(worldDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(worldDir, "level.dat_old"), []byte("corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, err := configpkg.ReadWorldSeed(appDir, "worlds/corrupt_old")
		if err == nil {
			t.Fatal("ReadWorldSeed() error = nil; want fallback parse error")
		}
		if errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ReadWorldSeed() error = %v; should not mask corrupt level.dat_old as os.ErrNotExist", err)
		}
	})

	t.Run("resolves relative appDir with absolute worldDir", func(t *testing.T) {
		t.Parallel()
		appDir := t.TempDir()
		worldDir := filepath.Join(appDir, "worlds", "rel_world")
		if err := os.MkdirAll(worldDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(worldDir, "level.dat"), buildLevelDat(t, true, wantSeed), 0o600); err != nil {
			t.Fatal(err)
		}

		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		relAppDir, err := filepath.Rel(wd, appDir)
		if err != nil {
			t.Fatalf("filepath.Rel failed: %v", err)
		}

		got, err := configpkg.ReadWorldSeed(relAppDir, worldDir)
		if err != nil {
			t.Fatalf("ReadWorldSeed(%q, %q) error = %v", relAppDir, worldDir, err)
		}
		if got != wantSeed {
			t.Fatalf("ReadWorldSeed() = %d; want %d", got, wantSeed)
		}
	})

	t.Run("rejects path traversal", func(t *testing.T) {
		t.Parallel()
		appDir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "level.dat"), buildLevelDat(t, true, wantSeed), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := configpkg.ReadWorldSeed(appDir, outside); err == nil {
			t.Fatal("expected error for worldDir outside appDir")
		}
		if _, err := configpkg.ReadWorldSeed(appDir, "../outside"); err == nil {
			t.Fatal("expected error for relative path traversal")
		}
	})
}
