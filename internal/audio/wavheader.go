package audio

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"time"
)

// A WAV header is not 44 bytes.
//
// It is 44 for the minimal RIFF/fmt/data layout that most examples show, and
// mavor assumed that everywhere it read a recording. Real writers disagree:
// ffmpeg emits a LIST/INFO chunk and puts the samples at byte 78, and
// libsndfile — which is what parec writes through — does the same. Reading
// from 44 then feeds tens of bytes of chunk headers to the recogniser as
// audio, and if the true offset is odd from there, every 16-bit sample is
// split across the wrong pair of bytes and the whole stream is noise.
//
// The final transcript never showed it, because whisper-cli parses the file
// properly. Only the paths that read the growing file themselves were
// affected: the live preview and the level meter.

// wavHeaderScanLimit bounds how far into a file the data chunk is looked for.
// A header is a few dozen bytes; anything past this is not a header we
// understand, and walking a corrupt file forever is worse than failing.
const wavHeaderScanLimit = 64 * 1024

// WAVDataOffset returns the byte offset where samples begin.
//
// It walks the RIFF chunk list rather than assuming a layout. The data chunk's
// declared SIZE is deliberately ignored: while parec is still recording, that
// field holds a placeholder and is corrected only when the file is closed.
// The offset is what matters and it is correct from the first write.
func WAVDataOffset(r io.ReaderAt) (int64, error) {
	var riff [12]byte
	if _, err := r.ReadAt(riff[:], 0); err != nil {
		return 0, fmt.Errorf("audio: read RIFF header: %w", err)
	}
	if string(riff[0:4]) != "RIFF" || string(riff[8:12]) != "WAVE" {
		return 0, fmt.Errorf("audio: not a RIFF/WAVE file")
	}

	pos := int64(12)
	var hdr [8]byte
	for pos < wavHeaderScanLimit {
		if _, err := r.ReadAt(hdr[:], pos); err != nil {
			return 0, fmt.Errorf("audio: no data chunk found: %w", err)
		}
		id := string(hdr[0:4])
		size := int64(binary.LittleEndian.Uint32(hdr[4:8]))
		if id == "data" {
			return pos + 8, nil
		}
		// Chunks are word-aligned: an odd size carries a pad byte that is
		// not counted in the size field.
		pos += 8 + size + (size & 1)
	}
	return 0, fmt.Errorf("audio: no data chunk within %d bytes", wavHeaderScanLimit)
}

// WAVInfo describes the format and duration of a RIFF/WAVE file.
type WAVInfo struct {
	AudioFormat   uint16
	Channels      uint16
	SampleRate    uint32
	BitsPerSample uint16
	DataOffset    int64
	DataBytes     int64
	Duration      time.Duration
}

// InspectWAV parses the RIFF/WAVE fmt and data chunks of path without loading
// audio samples into memory.
func InspectWAV(path string) (WAVInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return WAVInfo{}, fmt.Errorf("audio: open %s: %w", path, err)
	}
	defer f.Close()

	var riff [12]byte
	if _, err := f.ReadAt(riff[:], 0); err != nil {
		return WAVInfo{}, fmt.Errorf("audio: read RIFF header: %w", err)
	}
	if string(riff[0:4]) != "RIFF" || string(riff[8:12]) != "WAVE" {
		return WAVInfo{}, fmt.Errorf("audio: %s is not a RIFF/WAVE file", path)
	}

	var info WAVInfo
	var haveFmt, haveData bool
	pos := int64(12)
	var hdr [8]byte

	for pos < wavHeaderScanLimit {
		if _, err := f.ReadAt(hdr[:], pos); err != nil {
			return WAVInfo{}, fmt.Errorf("audio: incomplete WAV chunks in %s: %w", path, err)
		}
		id := string(hdr[0:4])
		size := int64(binary.LittleEndian.Uint32(hdr[4:8]))

		switch id {
		case "fmt ":
			if size < 16 {
				return WAVInfo{}, fmt.Errorf("audio: invalid fmt chunk size %d in %s", size, path)
			}
			var fmtBuf [16]byte
			if _, err := f.ReadAt(fmtBuf[:], pos+8); err != nil {
				return WAVInfo{}, fmt.Errorf("audio: read fmt chunk in %s: %w", path, err)
			}
			info.AudioFormat = binary.LittleEndian.Uint16(fmtBuf[0:2])
			info.Channels = binary.LittleEndian.Uint16(fmtBuf[2:4])
			info.SampleRate = binary.LittleEndian.Uint32(fmtBuf[4:8])
			info.BitsPerSample = binary.LittleEndian.Uint16(fmtBuf[14:16])
			if info.Channels == 0 || info.SampleRate == 0 || info.BitsPerSample == 0 || info.BitsPerSample%8 != 0 {
				return WAVInfo{}, fmt.Errorf("audio: invalid WAV format parameters in %s", path)
			}
			haveFmt = true
		case "data":
			info.DataOffset = pos + 8
			info.DataBytes = size
			haveData = true
		}

		if haveFmt && haveData {
			break
		}
		pos += 8 + size + (size & 1)
	}

	if !haveFmt {
		return WAVInfo{}, fmt.Errorf("audio: no fmt chunk found in %s", path)
	}
	if !haveData {
		return WAVInfo{}, fmt.Errorf("audio: no data chunk found in %s", path)
	}

	if info.DataBytes > 0 {
		bytesPerFrame := int64(info.Channels) * int64(info.BitsPerSample/8)
		seconds := float64(info.DataBytes) / float64(int64(info.SampleRate)*bytesPerFrame)
		info.Duration = time.Duration(seconds * float64(time.Second))
	}
	return info, nil
}
