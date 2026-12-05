package errors

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// RedactURL strips userinfo, query, and fragment from a URL or key=value DSN
// before writing an address into logs or error messages.
func RedactURL(raw string) string {
	if isKeyValueDSN(raw) {
		return redactKeyValueDSN(raw)
	}
	if !strings.Contains(raw, ",") {
		return redactSingleURL(raw)
	}

	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	inQuery := false
	for _, part := range parts {
		if inQuery && !strings.Contains(part, "://") {
			continue
		}
		inQuery = strings.ContainsAny(stripUserinfo(part), "?#")
		out = append(out, redactSingleURL(part))
	}
	return strings.Join(out, ",")
}

func redactSingleURL(raw string) string {
	prefix, rest := "", raw
	if i := strings.Index(raw, "://"); i >= 0 {
		prefix, rest = raw[:i+3], raw[i+3:]
	}
	raw = prefix + stripUserinfo(rest)

	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		u.User = nil
		u.RawQuery = ""
		u.ForceQuery = false
		u.Fragment = ""
		u.RawFragment = ""
		return u.String()
	}

	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	return raw
}

func stripUserinfo(rest string) string {
	span := rest
	if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		span = rest[:i]
	}
	authority := span
	if i := strings.IndexAny(span, "/?#"); i >= 0 {
		authority = span[:i]
	}
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		return rest[i+1:]
	}
	if at := strings.Index(span, "@"); at >= 0 && strings.Contains(span[:at], ":") {
		return rest[strings.LastIndex(span, "@")+1:]
	}
	return rest
}

func isKeyValueDSN(raw string) bool {
	if strings.Contains(raw, "://") {
		return false
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return false
	}
	key, _, ok := strings.Cut(fields[0], "=")
	if !ok || key == "" {
		return false
	}
	for _, r := range key {
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func redactKeyValueDSN(raw string) string {
	kept := make([]string, 0, 3)
	for _, field := range strings.Fields(raw) {
		key, _, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch key {
		case "host", "port", "dbname":
			kept = append(kept, field)
		}
	}
	return strings.Join(kept, " ")
}

// RedactURLError returns an error in which the URL of the first *url.Error in
// the chain is redacted by RedactURL without mutating the original error.
func RedactURLError(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	safe := RedactURL(ue.URL)
	if safe == ue.URL {
		return err
	}
	redacted := &url.Error{Op: ue.Op, URL: safe, Err: ue.Err}

	switch top := err.(type) {
	case *url.Error:
		return redacted
	case *Error:
		cp := *top
		cp.Err = RedactURLError(top.Err)
		return &cp
	}

	msg := strings.ReplaceAll(err.Error(), strconv.Quote(ue.URL), strconv.Quote(safe))
	msg = strings.ReplaceAll(msg, ue.URL, safe)
	return &urlRedactedError{msg: msg, orig: err, redacted: redacted}
}

type urlRedactedError struct {
	msg      string
	orig     error
	redacted *url.Error
}

func (e *urlRedactedError) Error() string        { return e.msg }
func (e *urlRedactedError) Unwrap() error        { return e.redacted }
func (e *urlRedactedError) Is(target error) bool { return errors.Is(e.orig, target) }
