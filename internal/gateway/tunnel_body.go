package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// parseTunnelDirectoryJSON strictly decodes a single top-level JSON object for
// remote tunnel POST directory/sessionID inspection. It fails closed on
// malformed JSON, non-object bodies, trailing tokens after the object,
// non-string directory/sessionID values, or duplicate/case-colliding
// directory/sessionID keys.
func parseTunnelDirectoryJSON(raw []byte) (sessionID, directory string, ok bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", "", true
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return "", "", false
	}
	delim, isDelim := tok.(json.Delim)
	if !isDelim || delim != '{' {
		return "", "", false
	}
	var seenDir, seenSession bool
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return "", "", false
		}
		key, isStr := keyTok.(string)
		if !isStr {
			return "", "", false
		}
		var rawVal json.RawMessage
		if err := dec.Decode(&rawVal); err != nil {
			return "", "", false
		}
		switch {
		case strings.EqualFold(key, "directory"):
			if seenDir {
				return "", "", false
			}
			seenDir = true
			valTrim := bytes.TrimSpace(rawVal)
			if len(valTrim) < 2 || valTrim[0] != '"' {
				return "", "", false
			}
			var s string
			if err := json.Unmarshal(valTrim, &s); err != nil {
				return "", "", false
			}
			directory = strings.TrimSpace(s)
		case strings.EqualFold(key, "sessionID"):
			if seenSession {
				return "", "", false
			}
			seenSession = true
			valTrim := bytes.TrimSpace(rawVal)
			if len(valTrim) < 2 || valTrim[0] != '"' {
				return "", "", false
			}
			var s string
			if err := json.Unmarshal(valTrim, &s); err != nil {
				return "", "", false
			}
			sessionID = strings.TrimSpace(s)
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return "", "", false
	}
	if endDelim, isDelim := endTok.(json.Delim); !isDelim || endDelim != '}' {
		return "", "", false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return "", "", false
	}
	return sessionID, directory, true
}
