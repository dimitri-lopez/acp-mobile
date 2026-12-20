package main

// The phone's actions as named Emacs commands (Doom lisp/phone-window.org,
// tickets T11/T12): the server calls an allowlisted command by name with
// string or number arguments, and Emacs owns what it does. The result comes
// back as JSON through a private temp file, because printing a large value
// back through emacsclient costs ~5 ms per KB.
//
// A daemon without the command layer (or without that command) answers
// errNoPhoneAPI, and callers fall back to their older direct elisp, so the
// app keeps working against an Emacs that has not loaded phone-window.el.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

var errNoPhoneAPI = errors.New("emacs has no phone command for this")

// phoneError is an error the Emacs command itself reported.
type phoneError struct{ msg string }

func (e *phoneError) Error() string { return e.msg }

// phoneCall runs the allowlisted Emacs command name with args (strings or
// ints) and returns the decoded {"ok":true,...} object.
func phoneCall(ctx context.Context, name string, args ...interface{}) (map[string]interface{}, error) {
	var parts []string
	for _, a := range args {
		switch v := a.(type) {
		case string:
			parts = append(parts, elispString(v))
		case int:
			parts = append(parts, strconv.Itoa(v))
		case int64:
			parts = append(parts, strconv.FormatInt(v, 10))
		default:
			return nil, fmt.Errorf("phoneCall: unsupported argument %T", a)
		}
	}
	f, err := os.CreateTemp("", "acp-phone-*.json")
	if err != nil {
		return nil, err
	}
	out := f.Name()
	f.Close()
	defer os.Remove(out)
	expr := fmt.Sprintf(`(if (fboundp 'dl/phone-call-to-file) (dl/phone-call-to-file %s (list %s) %s) 'no-phone-api)`,
		elispString(name), strings.Join(parts, " "), elispString(out))
	res, err := runEmacs(ctx, expr)
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, strings.TrimSpace(string(res)))
	}
	if strings.TrimSpace(string(res)) != "t" {
		// 'no-phone-api, or something that is not the command layer.
		return nil, errNoPhoneAPI
	}
	data, err := os.ReadFile(out)
	if err != nil || len(data) == 0 {
		// Answered without the command layer writing a result.
		return nil, errNoPhoneAPI
	}
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("bad result from emacs: %v", err)
	}
	if ok, _ := m["ok"].(bool); !ok {
		msg, _ := m["error"].(string)
		if strings.HasPrefix(msg, "Not allowed from the phone") || strings.HasPrefix(msg, "Not defined in this Emacs") {
			return nil, errNoPhoneAPI
		}
		return nil, &phoneError{msg}
	}
	return m, nil
}
