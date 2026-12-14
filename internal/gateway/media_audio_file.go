package gateway

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/llm"
)

// The adapter contract is MP3 only. Check a complete Layer III frame rather
// than trusting Content-Type, the file extension or a bare ID3 header.
func validGeneratedMP3(data []byte) bool {
	if len(data) < 10 || len(data) > llm.MaxGeneratedAudioBytes {
		return false
	}
	if bytes.HasPrefix(data, []byte("ID3")) {
		size := 0
		for _, b := range data[6:10] {
			if b >= 128 {
				return false
			}
			size = size*128 + int(b)
		}
		if size > len(data)-14 {
			return false
		}
		data = data[10+size:]
	}
	version, rate, bitrate := data[1]>>3&3, data[2]>>2&3, data[2]>>4
	if data[0] != 0xff || data[1]&0xe6 != 0xe2 || version == 1 || rate == 3 || bitrate == 0 || bitrate == 15 {
		return false
	}
	hz := [...]int{44100, 48000, 32000}[rate]
	kbps := [...]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}[bitrate]
	if version != 3 {
		kbps = [...]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}[bitrate]
		if version == 0 {
			hz /= 2
		}
	}
	return len(data) >= 144000*kbps/hz+int(data[2]>>1&1)
}

func checkAudioDestination(root *os.Root, dir, path string) error {
	if path == "" {
		return nil
	}
	if !filepath.IsLocal(path) || !strings.EqualFold(filepath.Ext(path), ".mp3") || strings.ContainsAny(path, ":\r\n\x00") || strings.TrimSpace(path) != path {
		return errors.New("outputPath must be a new workspace-relative .mp3 file")
	}
	if _, err := resolveSafeWorkspaceMediaPath(dir, path, false); err != nil {
		return err
	}
	cur := ""
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.Contains(part, `\`) {
			return errors.New("invalid audio output path component")
		}
		cur = filepath.Join(cur, part)
		st, err := root.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !st.IsDir() || cur == filepath.Clean(path) {
			return errors.New("audio output exists or contains a non-directory or symlink")
		}
	}
	return nil
}

// Keep the opened workspace root through approval, network I/O and publish.
// Link instead of rename so a concurrent writer can never be overwritten.
func publishAudio(root *os.Root, path string, data []byte, check func() error) error {
	parent, err := root.OpenRoot(".")
	if err != nil {
		return err
	}
	defer func() { parent.Close() }()
	for _, part := range strings.Split(filepath.ToSlash(filepath.Dir(path)), "/") {
		if part == "." {
			continue
		}
		if err := parent.Mkdir(part, 0755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		before, err := parent.Lstat(part)
		if err != nil || !before.IsDir() {
			return errors.New("audio destination is not a plain directory")
		}
		next, err := parent.OpenRoot(part)
		if err != nil {
			return err
		}
		parent.Close()
		parent = next
		if pinned, err := parent.Stat("."); err != nil || !os.SameFile(before, pinned) {
			return errors.New("audio destination changed")
		}
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := ".audio-" + hex.EncodeToString(nonce[:])
	f, err := parent.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer parent.Remove(tmp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := check(); err != nil {
		return err
	}
	if err := checkAudioDestination(root, root.Name(), path); err != nil {
		return err
	}
	current, err := root.Stat(filepath.Dir(path))
	pinned, statErr := parent.Stat(".")
	if err != nil || statErr != nil || !os.SameFile(pinned, current) {
		return errors.New("audio destination changed before publish")
	}
	return parent.Link(tmp, filepath.Base(path))
}
