package errors

import (
	"errors"
	"net/url"
	"reflect"
	"regexp"
	"slices"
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

// RedactURLError returns err with the URL of every *url.Error in its tree
// redacted by RedactURL, and with the same URLs replaced in the text of the
// errors around them, including the Message of an *Error. The original error is
// not mutated, and err itself is returned when nothing needs redacting. The
// cause of a failed url.Parse is replaced when it quotes the input.
//
// errors.Is with a sentinel, KindOf, IsFault and IsRetryable give the same
// results as for err; an *Error that had to be copied does not match its own
// pointer. errors.As finds the redacted *url.Error and *Error values. Other
// error types that wrap a redacted URL are found as their original values, so do
// not log their text or causes. Only URLs held by a *url.Error are recognized.
func RedactURLError(err error) error {
	r := &urlRedactor{}
	r.collect(err)
	if len(r.replacements) == 0 {
		return err
	}
	// 长的先替换，避免一个 URL 是另一个的前缀时留下后半段。
	slices.SortStableFunc(r.replacements, func(a, b [2]string) int { return len(b[0]) - len(a[0]) })
	r.nodes = 0
	redacted, _ := r.rebuild(err)
	return redacted
}

// urlRedactor 先收集整棵错误树里要替换的 URL，再逐节点复制需要脱敏的部分。
// 节点上限与分类器一致，只防自引用 Unwrap 与钻石形 Join 的指数展开。
type urlRedactor struct {
	nodes        int
	replacements [][2]string
}

func (r *urlRedactor) collect(err error) {
	r.nodes++
	if r.nodes > maxClassifyNodes || isNilError(err) {
		return
	}
	if ue, ok := err.(*url.Error); ok {
		if safe, changed := redactOneURLError(ue); changed {
			r.replacements = append(r.replacements,
				[2]string{ue.Error(), safe.Error()},
				[2]string{strconv.Quote(ue.URL), strconv.Quote(safe.URL)},
				[2]string{ue.URL, safe.URL})
		}
	}
	for _, child := range unwrapAll(err) {
		r.collect(child)
	}
}

func redactOneURLError(ue *url.Error) (*url.Error, bool) {
	safe := RedactURL(ue.URL)
	if safe == ue.URL {
		return ue, false
	}
	cause := ue.Err
	if ue.Op == "parse" && !isNilError(cause) && strings.Contains(cause.Error(), `"`) {
		// net/url 的解析错误会引用输入片段，如 invalid port ":密码" after host。
		cause = errors.New("invalid URL")
	}
	return &url.Error{Op: ue.Op, URL: safe, Err: cause}, true
}

func (r *urlRedactor) text(s string) string {
	for _, pair := range r.replacements {
		s = strings.ReplaceAll(s, pair[0], pair[1])
	}
	return s
}

// rebuild 返回脱敏后的节点，以及它是否与原节点不同。
func (r *urlRedactor) rebuild(err error) (error, bool) {
	r.nodes++
	if r.nodes > maxClassifyNodes {
		return errors.New("error tree too large to redact"), true
	}
	if isNilError(err) {
		return err, false
	}
	if ue, ok := err.(*url.Error); ok {
		safe, changed := redactOneURLError(ue)
		cause, causeChanged := r.rebuild(safe.Err)
		if !changed && !causeChanged {
			return err, false
		}
		return &url.Error{Op: safe.Op, URL: safe.URL, Err: cause}, true
	}

	children := unwrapAll(err)
	rebuilt, changed := make([]error, len(children)), false
	for i, child := range children {
		next, childChanged := r.rebuild(child)
		rebuilt[i] = next
		changed = changed || childChanged
	}
	if e, ok := err.(*Error); ok {
		msg := r.text(e.Message)
		if !changed && msg == e.Message {
			return err, false
		}
		cp := *e
		cp.Message, cp.Err = msg, rebuilt[0]
		return &cp, true
	}
	original := err.Error()
	msg := r.text(original)
	if !changed && msg == original {
		return err, false
	}
	node := redactedNode{msg: msg, orig: err}
	if _, single := err.(interface{ Unwrap() error }); !single {
		return &redactedJoin{redactedNode: node, children: rebuilt}, true
	}
	link := redactedLink{redactedNode: node, child: rebuilt[0]}
	if t, ok := err.(timeouter); ok {
		return &redactedTimeout{redactedLink: link, timeouter: t}, true
	}
	return &link, true
}

// redactedNode 代替文本含敏感 URL 的节点：文本与子错误已脱敏，匹配与分类仍按原节点。
type redactedNode struct {
	msg  string
	orig error
}

func (n *redactedNode) Error() string        { return n.msg }
func (n *redactedNode) Is(target error) bool { return errors.Is(n.orig, target) }
func (n *redactedNode) original() error      { return n.orig }

// As 只投影原节点自身；子错误由 errors.As 沿脱敏后的 Unwrap 继续查找。
func (n *redactedNode) As(target any) bool {
	v := reflect.ValueOf(target).Elem()
	if !reflect.TypeOf(n.orig).AssignableTo(v.Type()) {
		return false
	}
	v.Set(reflect.ValueOf(n.orig))
	return true
}

type redactedLink struct {
	redactedNode
	child error
}

func (n *redactedLink) Unwrap() error { return n.child }

type redactedJoin struct {
	redactedNode
	children []error
}

func (n *redactedJoin) Unwrap() []error { return n.children }

type timeouter interface{ Timeout() bool }

// redactedTimeout 保留原节点的 Timeout，外层 *url.Error 与 net.Error 的判断依赖它。
type redactedTimeout struct {
	redactedLink
	timeouter
}
