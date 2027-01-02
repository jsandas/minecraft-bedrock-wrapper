package config

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	levelDatHeaderSize = 8
	maxLevelDatSize    = 16 * 1024 * 1024
	maxNBTDepth        = 64

	nbtTagEnd       byte = 0
	nbtTagByte      byte = 1
	nbtTagShort     byte = 2
	nbtTagInt       byte = 3
	nbtTagLong      byte = 4
	nbtTagFloat     byte = 5
	nbtTagDouble    byte = 6
	nbtTagByteArray byte = 7
	nbtTagString    byte = 8
	nbtTagList      byte = 9
	nbtTagCompound  byte = 10
	nbtTagIntArray  byte = 11
	nbtTagLongArray byte = 12
)

// ErrSeedNotFound is returned when a Bedrock level.dat file does not contain a RandomSeed tag.
var ErrSeedNotFound = errors.New("RandomSeed tag not found in level.dat")

// ReadWorldSeed reads the RandomSeed value from level.dat inside worldDir
// (scoped under appDir), falling back to level.dat_old if level.dat fails.
func ReadWorldSeed(appDir, worldDir string) (int64, error) {
	if appDir == "" || worldDir == "" {
		return 0, fmt.Errorf("appDir and worldDir must be non-empty")
	}

	cleanAppDir, err := filepath.Abs(appDir)
	if err != nil {
		return 0, fmt.Errorf("resolving app directory: %w", err)
	}
	relWorldDir := worldDir
	if filepath.IsAbs(relWorldDir) {
		rel, relErr := filepath.Rel(cleanAppDir, filepath.Clean(relWorldDir))
		if relErr != nil {
			return 0, fmt.Errorf("resolving world directory: %w", relErr)
		}
		relWorldDir = rel
	}
	relWorldDir = filepath.Clean(relWorldDir)

	root, err := os.OpenRoot(cleanAppDir)
	if err != nil {
		return 0, fmt.Errorf("error opening app root: %w", err)
	}
	defer root.Close()

	primaryPath := filepath.Join(relWorldDir, "level.dat")
	seed, primaryErr := readSeedFile(root, primaryPath)
	if primaryErr == nil {
		return seed, nil
	}

	fallbackPath := filepath.Join(relWorldDir, "level.dat_old")
	seed, fallbackErr := readSeedFile(root, fallbackPath)
	if fallbackErr == nil {
		return seed, nil
	}
	if errors.Is(primaryErr, os.ErrNotExist) && !errors.Is(fallbackErr, os.ErrNotExist) {
		return 0, fallbackErr
	}

	return 0, primaryErr
}

func readSeedFile(root *os.Root, relPath string) (int64, error) {
	f, err := root.Open(relPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxLevelDatSize+1))
	if err != nil {
		return 0, err
	}
	if len(data) > maxLevelDatSize {
		return 0, fmt.Errorf("level.dat exceeds maximum size of %d bytes", maxLevelDatSize)
	}

	return ParseLevelDatSeed(data)
}

// ParseLevelDatSeed parses a Bedrock Edition level.dat buffer (8-byte header
// followed by little-endian NBT) and returns the root RandomSeed TAG_Long value.
func ParseLevelDatSeed(data []byte) (int64, error) {
	if len(data) < levelDatHeaderSize {
		return 0, fmt.Errorf("level.dat too short: %d bytes", len(data))
	}

	payloadLen := binary.LittleEndian.Uint32(data[4:8])
	if payloadLen == 0 {
		return 0, fmt.Errorf("level.dat has empty payload")
	}

	if uint64(levelDatHeaderSize)+uint64(payloadLen) > uint64(len(data)) {
		return 0, fmt.Errorf("level.dat truncated: declared %d payload bytes, have %d", payloadLen, len(data)-levelDatHeaderSize)
	}

	payload := data[levelDatHeaderSize : levelDatHeaderSize+int(payloadLen)]
	return parseNBTRandomSeed(payload)
}

func parseNBTRandomSeed(payload []byte) (int64, error) {
	if len(payload) < 1 {
		return 0, fmt.Errorf("NBT payload is empty")
	}

	off := 0
	rootTag := payload[off]
	off++
	if rootTag != nbtTagCompound {
		return 0, fmt.Errorf("unexpected root NBT tag %d, want compound (%d)", rootTag, nbtTagCompound)
	}

	_, nextOff, err := readNBTString(payload, off)
	if err != nil {
		return 0, fmt.Errorf("reading root NBT name: %w", err)
	}
	off = nextOff

	for off < len(payload) {
		tagType := payload[off]
		off++
		if tagType == nbtTagEnd {
			return 0, ErrSeedNotFound
		}

		name, nameEnd, err := readNBTString(payload, off)
		if err != nil {
			return 0, fmt.Errorf("reading NBT tag name: %w", err)
		}
		off = nameEnd

		if tagType == nbtTagLong && name == "RandomSeed" {
			valEnd, err := advanceOffset(len(payload), off, 8)
			if err != nil {
				return 0, fmt.Errorf("reading RandomSeed value: %w", err)
			}
			var seed int64
			if _, err := binary.Decode(payload[off:valEnd], binary.LittleEndian, &seed); err != nil {
				return 0, fmt.Errorf("decoding RandomSeed value: %w", err)
			}
			return seed, nil
		}

		valEnd, err := skipNBTValue(tagType, payload, off, 1)
		if err != nil {
			return 0, fmt.Errorf("skipping NBT tag %q (type %d): %w", name, tagType, err)
		}
		off = valEnd
	}

	return 0, ErrSeedNotFound
}

func readNBTString(buf []byte, off int) (string, int, error) {
	hdrEnd, err := advanceOffset(len(buf), off, 2)
	if err != nil {
		return "", 0, err
	}
	length := int(binary.LittleEndian.Uint16(buf[off:hdrEnd]))
	strEnd, err := advanceOffset(len(buf), hdrEnd, length)
	if err != nil {
		return "", 0, err
	}
	return string(buf[hdrEnd:strEnd]), strEnd, nil
}

func skipNBTValue(tagType byte, buf []byte, off, depth int) (int, error) {
	if depth > maxNBTDepth {
		return 0, fmt.Errorf("NBT nesting depth exceeded %d", maxNBTDepth)
	}

	switch tagType {
	case nbtTagByte:
		return advanceOffset(len(buf), off, 1)
	case nbtTagShort:
		return advanceOffset(len(buf), off, 2)
	case nbtTagInt, nbtTagFloat:
		return advanceOffset(len(buf), off, 4)
	case nbtTagLong, nbtTagDouble:
		return advanceOffset(len(buf), off, 8)
	case nbtTagByteArray:
		return skipNBTArray(buf, off, 1)
	case nbtTagString:
		_, nextOff, err := readNBTString(buf, off)
		return nextOff, err
	case nbtTagList:
		hdrEnd, err := advanceOffset(len(buf), off, 5)
		if err != nil {
			return 0, err
		}
		elemType := buf[off]
		var count int32
		if _, err := binary.Decode(buf[off+1:hdrEnd], binary.LittleEndian, &count); err != nil {
			return 0, fmt.Errorf("decoding NBT list length: %w", err)
		}
		if count < 0 {
			return 0, fmt.Errorf("negative NBT list length %d", count)
		}
		cur := hdrEnd
		for range count {
			nextOff, skipErr := skipNBTValue(elemType, buf, cur, depth+1)
			if skipErr != nil {
				return 0, skipErr
			}
			cur = nextOff
		}
		return cur, nil
	case nbtTagCompound:
		cur := off
		for cur < len(buf) {
			t := buf[cur]
			cur++
			if t == nbtTagEnd {
				return cur, nil
			}
			_, nameEnd, err := readNBTString(buf, cur)
			if err != nil {
				return 0, err
			}
			nextOff, err := skipNBTValue(t, buf, nameEnd, depth+1)
			if err != nil {
				return 0, err
			}
			cur = nextOff
		}
		return 0, fmt.Errorf("unterminated NBT compound")
	case nbtTagIntArray:
		return skipNBTArray(buf, off, 4)
	case nbtTagLongArray:
		return skipNBTArray(buf, off, 8)
	default:
		return 0, fmt.Errorf("unknown NBT tag type %d", tagType)
	}
}

func skipNBTArray(buf []byte, off, elemSize int) (int, error) {
	hdrEnd, err := advanceOffset(len(buf), off, 4)
	if err != nil {
		return 0, err
	}
	var count int32
	if _, err := binary.Decode(buf[off:hdrEnd], binary.LittleEndian, &count); err != nil {
		return 0, fmt.Errorf("decoding NBT array length: %w", err)
	}
	if count < 0 {
		return 0, fmt.Errorf("negative NBT array length %d", count)
	}
	remaining := len(buf) - hdrEnd
	if int64(count) > int64(remaining)/int64(elemSize) {
		return 0, fmt.Errorf("NBT array length %d (element size %d) exceeds remaining %d bytes", count, elemSize, remaining)
	}
	return hdrEnd + int(count)*elemSize, nil
}

func advanceOffset(total, off, delta int) (int, error) {
	if off < 0 || delta < 0 || off > total || delta > total-off {
		return 0, fmt.Errorf("unexpected end of NBT data at offset %d (need %d bytes, have %d)", off, delta, total-off)
	}
	return off + delta, nil
}
