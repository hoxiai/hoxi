package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

type preparedPatch struct {
	body  string
	ops   []patchFileOp
	files patchFiles
}

// Accept the documented patch field or its legacy diff alias, never two
// competing bodies. A struct or map decoder silently discards duplicate keys.
func preparePatch(input json.RawMessage) (*preparedPatch, error) {
	d := json.NewDecoder(bytes.NewReader(input))
	begin, err := d.Token()
	if err != nil || begin != json.Delim('{') {
		return nil, errors.New("apply_patch requires an object with one patch or diff field")
	}
	key, err := d.Token()
	if err != nil || (key != "patch" && key != "diff") {
		return nil, errors.New("expected a patch or diff field")
	}
	var body string
	if err := d.Decode(&body); err != nil || strings.TrimSpace(body) == "" {
		return nil, errors.New("patch text is required")
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return nil, errors.New("ambiguous patch arguments: expected exactly one field")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("unexpected trailing patch arguments")
	}
	ops, err := parseMultiFilePatch(body)
	if err != nil {
		return nil, err
	}
	if len(ops) == 0 {
		return nil, errors.New("no file operations found in patch")
	}
	return &preparedPatch{body: body, ops: ops}, nil
}
