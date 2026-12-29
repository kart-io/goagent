package errors

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const schemeExpr = `(?:jdbc:)?[A-Za-z][A-Za-z0-9+.-]*://`

var (
	// schemePrefix 只认合法协议名，"://" 出现在凭据、query 或 DSN 值里时不当作协议头。
	schemePrefix = regexp.MustCompile(`^` + schemeExpr)
	// addressBreak 是多地址列表的分隔处：逗号后紧跟新地址的协议头。其他逗号属于凭据、路径或 query。
	addressBreak = regexp.MustCompile(`(,\s*)` + schemeExpr)
	hostPort     = regexp.MustCompile(`^(?:\[[^\]\s]*\]|[^:\s]*)(?::[0-9]*)?$`)
	dsnKey       = regexp.MustCompile(`^\s*[\p{L}\p{N}_]+\s*=`)
)

const dsnSpace = " \t\n\r\v\f"

// RedactURL strips userinfo, query, and fragment from a URL, a comma-separated
// list of URLs, or a key=value DSN before writing an address into logs or error
// messages. A DSN keeps only host, port and dbname. Input that can be read in
// more than one way loses the doubtful part, so an address with unescaped
// credentials may come back incomplete.
func RedactURL(raw string) string {
	if dsnKey.MatchString(raw) {
		return redactKeyValueDSN(raw)
	}
	var out strings.Builder
	inQuery := false
	for {
		loc := addressBreak.FindStringSubmatchIndex(raw)
		segment := raw
		if loc != nil {
			segment = raw[:loc[0]]
		}
		safe, hasQuery := redactSingleURL(segment, inQuery)
		out.WriteString(safe)
		if loc == nil {
			return out.String()
		}
		inQuery = inQuery || hasQuery
		out.WriteString(raw[loc[2]:loc[3]])
		raw = raw[loc[3]:]
	}
}

// redactSingleURL 脱敏一个地址，并返回它是否带 query 或 fragment。afterQuery 表示前面的地址带
// query，本段可能只是那个 query 里的参数值，"&" 之后的参数一并去掉。
func redactSingleURL(raw string, afterQuery bool) (string, bool) {
	prefix := schemePrefix.FindString(raw)
	rest, hasQuery := stripCredentials(raw[len(prefix):])
	if afterQuery {
		rest, _, _ = strings.Cut(rest, "&")
	}
	raw = prefix + rest
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.String(), hasQuery
	}
	return raw, hasQuery
}

// stripCredentials 去掉协议头之后部分的 userinfo、query 与 fragment，并返回是否有 query 或 fragment。
func stripCredentials(rest string) (string, bool) {
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		kept, hasQuery := cutQuery(rest[i+1:])
		// 省略协议头的后续地址可能各有 userinfo，如 "h1/app,user:pw@h2/app"。
		parts := strings.Split(kept, ",")
		for i, part := range parts[1:] {
			parts[i+1], _ = stripCredentials(part)
		}
		return strings.Join(parts, ","), hasQuery
	}

	// authority 没有 "@"：要么没有 userinfo，要么密码里有未转义的 "/"、"?"、"#" 或空白。
	span := rest
	if isHostList(authority) {
		if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
			span = rest[:i]
		}
		// 主机合法且 "@" 之前已有 key=value 形式的参数，"@" 属于参数值而不是 userinfo。
		q, last := strings.IndexAny(span, "?#"), strings.LastIndex(span, "@")
		if q >= 0 && q < last && strings.Contains(span[q:last], "=") {
			span = span[:q]
		}
	}
	first := strings.Index(span, "@")
	if first < 0 || !strings.Contains(span[:first], ":") {
		return cutQuery(rest)
	}
	last := strings.LastIndex(span, "@")
	kept, hasQuery := cutQuery(rest[last+1:])
	if strings.ContainsAny(span[:last], "?#") {
		// 去掉的部分可能是 query，"@" 之后也可能还是参数。
		if i := strings.IndexAny(kept, "&="); i >= 0 {
			kept = kept[:i]
		}
		hasQuery = true
	}
	return kept, hasQuery
}

func cutQuery(s string) (string, bool) {
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		return s[:i], true
	}
	return s, false
}

func isHostList(authority string) bool {
	for host := range strings.SplitSeq(authority, ",") {
		if !hostPort.MatchString(host) {
			return false
		}
	}
	return true
}

// redactKeyValueDSN 按 libpq 的写法解析：等号两侧可有空白，值可用单引号包住，反斜杠转义下一个字符。
// 无法解析时丢弃剩余部分。
func redactKeyValueDSN(raw string) string {
	var kept []string
	for dsnKey.MatchString(raw) {
		key, rest, _ := strings.Cut(raw, "=")
		key = strings.TrimSpace(key)
		rest = strings.TrimLeft(rest, dsnSpace)
		end := dsnValueEnd(rest)
		value := rest[:end]
		raw = rest[end:]
		switch key {
		case "host", "port", "dbname":
			// dbname 可以是另一个连接串，其中可能有凭据。
			if !strings.ContainsAny(value, "=@") {
				kept = append(kept, key+"="+value)
			}
		}
	}
	return strings.Join(kept, " ")
}

// dsnValueEnd 返回值的结束位置；引号未闭合时值一直到末尾。
func dsnValueEnd(s string) int {
	quoted := strings.HasPrefix(s, "'")
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			i++
		case quoted && i > 0 && s[i] == '\'':
			return i + 1
		case !quoted && strings.IndexByte(dsnSpace, s[i]) >= 0:
			return i
		}
	}
	return len(s)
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
