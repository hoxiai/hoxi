package computer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

func imageDigest(b64 string) string {
	if b64 == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(b64))
	return hex.EncodeToString(sum[:])
}

// snapshotAXFingerprint builds a deterministic digest of the observable window
// geometry and non-secure accessibility elements so post-input receipts can
// report whether an action visibly changed the UI.
func snapshotAXFingerprint(snap Snapshot) string {
	h := sha256.New()
	writePart := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	writePart(snap.WindowID)
	for _, w := range snap.Windows {
		if w.ID == snap.WindowID {
			writePart(w.Title)
			writePart(formatRectFingerprint(w.Bounds))
			break
		}
	}
	writePart(strconv.Itoa(len(snap.Windows)))
	writePart(strconv.FormatBool(snap.ElementsComplete))
	elems := snap.Elements
	if len(elems) > 300 {
		elems = elems[:300]
	}
	for _, el := range elems {
		writePart(el.Role)
		if !el.Secure {
			writePart(el.Name)
			writePart(el.Value)
		} else {
			writePart("<secure>")
		}
		writePart(strconv.FormatBool(el.Focused))
		writePart(strconv.FormatBool(el.Disabled))
		writePart(formatRectFingerprint(el.Bounds))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func formatRectFingerprint(r Rect) string {
	return fmt.Sprintf("%d,%d,%d,%d", int(r.X), int(r.Y), int(r.Width), int(r.Height))
}

// computeActionChanged compares pre-input and post-input observations (both AX
// tree and optional screenshot digests) to tell the caller whether the window's
// observable state changed after an input action.
func computeActionChanged(beforeSnap Snapshot, beforeImgDigest string, afterSnap Snapshot) *bool {
	hasAX := len(beforeSnap.Elements) > 0 || len(afterSnap.Elements) > 0 ||
		strings.TrimSpace(beforeSnap.WindowID) != strings.TrimSpace(afterSnap.WindowID)
	afterImgDigest := imageDigest(afterSnap.Image)
	hasComparableImages := beforeImgDigest != "" && afterImgDigest != ""
	if !hasAX && !hasComparableImages {
		return nil
	}
	changed := false
	if hasAX && snapshotAXFingerprint(beforeSnap) != snapshotAXFingerprint(afterSnap) {
		changed = true
	}
	if hasComparableImages && beforeImgDigest != afterImgDigest {
		changed = true
	}
	return &changed
}
