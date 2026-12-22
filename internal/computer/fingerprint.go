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
func triStateTag(v *bool) string {
	if v == nil {
		return "-"
	}
	if *v {
		return "1"
	}
	return "0"
}

func snapshotAXFingerprintFiltered(snap Snapshot, includeOCR bool) string {
	h := sha256.New()
	writePart := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	writePart(snap.WindowID)
	if win, ok := snapshotWindow(snap, snap.WindowID); ok {
		writePart(win.Title)
		writePart(formatRectFingerprint(win.Bounds))
	}
	writePart(strconv.Itoa(len(snap.Windows)))
	writePart(strconv.FormatBool(snap.ElementsComplete))
	elems := snap.Elements
	if len(elems) > 300 {
		elems = elems[:300]
	}
	for _, el := range elems {
		if !includeOCR && el.Source == "ocr" {
			continue
		}
		writePart(el.Role)
		if !el.Secure {
			writePart(el.Name)
			writePart(el.Value)
			writePart(triStateTag(el.Checked))
			writePart(triStateTag(el.Selected))
			writePart(triStateTag(el.Expanded))
		} else {
			writePart("<secure>")
		}
		writePart(strconv.FormatBool(el.Focused))
		writePart(strconv.FormatBool(el.Disabled))
		writePart(formatRectFingerprint(el.Bounds))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func snapshotAXFingerprint(snap Snapshot) string {
	return snapshotAXFingerprintFiltered(snap, true)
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
	afterImgDigest := afterSnap.rawImageDigest
	if afterImgDigest == "" {
		afterImgDigest = imageDigest(afterSnap.Image)
	}
	hasComparableImages := beforeImgDigest != "" && afterImgDigest != ""
	if !hasAX && !hasComparableImages {
		return nil
	}
	includeOCR := beforeSnap.OCRApplied
	if !includeOCR {
		for _, el := range beforeSnap.Elements {
			if el.Source == "ocr" {
				includeOCR = true
				break
			}
		}
	}
	changed := false
	if hasAX && snapshotAXFingerprintFiltered(beforeSnap, includeOCR) != snapshotAXFingerprintFiltered(afterSnap, includeOCR) {
		changed = true
	}
	if hasComparableImages && beforeImgDigest != afterImgDigest {
		changed = true
	}
	return &changed
}
