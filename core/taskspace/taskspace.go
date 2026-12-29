// Package taskspace stores the structured working state of one task (plans,
// notes, findings and artifact records) in a host-owned durable.Store, so that
// it survives context compaction and process restarts and can be shared with
// sub-agents through narrowed views.
//
// The host binds the task with WithTask and may narrow access with WithView;
// a Space never invents a task ID or reads the clock. Each task is a
// durable.Scoped namespace, removed by Space.Release when the task ends.
package taskspace

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	agentErrors "github.com/kart-io/goagent/errors"
)

// Class partitions entries by meaning; each class has a fixed ClassSpec.
type Class string

// Entry classes.
const (
	ClassPlan     Class = "plan"
	ClassNote     Class = "note"
	ClassFinding  Class = "finding"
	ClassArtifact Class = "artifact"
)

// ClassSpec declares how entries of a class may be written. Immutable entries
// accept a rewrite only with identical content, which then succeeds without a
// new version. SystemKeys are last key segments that only host code may write
// (Put.System). MaxBody is the body limit in bytes.
type ClassSpec struct {
	Mutable     bool
	RequireRefs bool
	SystemKeys  []string
	MaxBody     int
}

// KeyApproved is the plan entry holding the latest approved plan; only host
// code writes it.
const KeyApproved = "approved"

var classes = map[Class]ClassSpec{
	ClassPlan:     {Mutable: true, SystemKeys: []string{KeyApproved}, MaxBody: 64 << 10},
	ClassNote:     {Mutable: true, MaxBody: 100000},
	ClassFinding:  {RequireRefs: true, MaxBody: 16 << 10},
	ClassArtifact: {RequireRefs: true, MaxBody: 4 << 10},
}

// Classes returns every class in a stable order.
func Classes() []Class {
	out := make([]Class, 0, len(classes))
	for c := range classes {
		out = append(out, c)
	}
	slices.Sort(out)
	return out
}

// SpecOf returns the spec of c and whether c is a known class.
func SpecOf(c Class) (ClassSpec, bool) {
	spec, ok := classes[c]
	spec.SystemKeys = slices.Clone(spec.SystemKeys)
	return spec, ok
}

// RefKind names what a Ref points to.
type RefKind string

// Reference kinds.
const (
	RefFile          RefKind = "file"
	RefEntry         RefKind = "entry"
	RefSpill         RefKind = "spill"
	RefContextResult RefKind = "context_result"
	RefURL           RefKind = "url"
)

// Ref points at evidence for an entry. File refs require SHA256 of the file;
// entry refs use the locator "class/key@version" and carry the target's
// Digest in SHA256, so a later version of the target no longer resolves.
type Ref struct {
	Kind    RefKind `json:"kind"`
	Locator string  `json:"locator"`
	SHA256  string  `json:"sha256,omitempty"`
}

// Entry is one stored item. Version grows by one on every accepted write;
// Digest covers Body, Refs and Supersedes. Author is the delegation chain of
// the principal bound to the writing context, empty without one.
type Entry struct {
	Class      Class    `json:"class"`
	Key        string   `json:"key"`
	Version    int64    `json:"version"`
	Body       string   `json:"body"`
	Refs       []Ref    `json:"refs,omitempty"`
	Supersedes string   `json:"supersedes,omitempty"`
	Author     []string `json:"author,omitempty"`
	Digest     string   `json:"digest"`
}

// Summary describes an entry without its body. Seq orders entries by their
// last write within the task.
type Summary struct {
	Class   Class  `json:"class"`
	Key     string `json:"key"`
	Version int64  `json:"version"`
	Digest  string `json:"digest"`
	Seq     int64  `json:"seq"`
	Bytes   int    `json:"bytes"`
}

// Put is one write. ExpectVersion, when set, makes the write conditional on
// the current version (0 for an absent entry); an identical rewrite of an
// immutable entry succeeds without checking it. WriteKey identifies a retry
// of the same logical write: a write whose key is still in the entry's recent
// ledger returns the earlier result instead of writing again; it must be valid
// UTF-8. At most 16 Refs
// with locators of at most 1024 bytes are accepted. Supersedes names the
// corrected entry of the same class as key@version; only its form is checked,
// not that the target exists. System may only be set by host code, never
// from model arguments.
type Put struct {
	Class         Class
	Key           string
	Body          string
	Refs          []Ref
	Supersedes    string
	ExpectVersion *int64
	WriteKey      string
	System        bool
}

// Result is the outcome of an accepted write.
type Result struct {
	Class   Class  `json:"class"`
	Key     string `json:"key"`
	Version int64  `json:"version"`
	Digest  string `json:"digest"`
}

// Space is the store of every task's entries; the task comes from ctx.
// Calls without a task fail with KindPermissionDenied, as do reads and writes
// outside the context's View.
type Space interface {
	Read(ctx context.Context, c Class, key string) (Entry, error)
	// List returns summaries ordered by Seq; an empty class lists every class.
	List(ctx context.Context, c Class, prefix string) ([]Summary, error)
	Write(ctx context.Context, p Put) (Result, error)
	// Recall reports the result of an earlier write with writeKey, if it is
	// still in the entry's recent ledger. The key must be writable in the
	// view of ctx.
	Recall(ctx context.Context, c Class, key, writeKey string) (Result, bool, error)
	// Resolve reads the entry an entry Ref points at and fails with
	// KindConflict when it has moved past the referenced version or digest.
	Resolve(ctx context.Context, ref Ref) (Entry, error)
	// Release removes the task's namespace. The task cannot be used again;
	// call it only when the task will never resume, and never while holding
	// a write in progress on the same goroutine.
	Release(ctx context.Context, task string) error
}

type taskKey struct{}

// WithTask binds the task whose space calls in ctx use.
func WithTask(ctx context.Context, task string) context.Context {
	return context.WithValue(ctx, taskKey{}, task)
}

// TaskFrom returns the task bound by WithTask.
func TaskFrom(ctx context.Context) string {
	task, _ := ctx.Value(taskKey{}).(string)
	return task
}

// View limits the key prefixes a context may read and write. Prefixes are ""
// (everything) or end in "/". A context without a View reads and writes
// everything except reserved prefixes.
//
// For each write prefix W, W+"agents/" is reserved for sub-agents and only
// writable through a longer prefix granted explicitly.
type View struct {
	Read  []string
	Write []string
}

// AgentsSegment is the reserved segment under which sub-agents write.
const AgentsSegment = "agents/"

type viewKey struct{}

var fullView = View{Read: []string{""}, Write: []string{""}}

// WithView narrows the view of ctx to v. Every read prefix of v must lie
// inside a current read prefix. Every write prefix must be writable in the
// current view or be exactly the ChildPrefix of a current write prefix, and
// every current write prefix nested under it must be kept, so a view can
// never reach a reserved agents/ area other than its own child's. Widening
// fails with KindPermissionDenied.
func WithView(ctx context.Context, v View) (context.Context, error) {
	cur := ViewFrom(ctx)
	for _, set := range []struct {
		next  []string
		allow func(string) bool
	}{
		{v.Read, func(p string) bool { _, ok := longest(cur.Read, p); return ok }},
		{v.Write, func(p string) bool {
			return (cur.canWrite(p) || cur.isChildPrefix(p)) && cur.keepsNested(p, v.Write)
		}},
	} {
		for _, p := range set.next {
			if p != "" && (!strings.HasSuffix(p, "/") || strings.HasPrefix(p, "/") || strings.Contains(p, "//")) {
				return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "视图前缀 %q 须以 / 结尾且不能以 / 开头", p)
			}
			if !set.allow(p) {
				return nil, agentErrors.Newf(agentErrors.KindPermissionDenied, "视图前缀 %q 超出当前视图", p)
			}
		}
	}
	return context.WithValue(ctx, viewKey{}, View{Read: slices.Clone(v.Read), Write: slices.Clone(v.Write)}), nil
}

// ViewFrom returns the view of ctx, the full view when none is set.
func ViewFrom(ctx context.Context) View {
	if v, ok := ctx.Value(viewKey{}).(View); ok {
		return View{Read: slices.Clone(v.Read), Write: slices.Clone(v.Write)}
	}
	return View{Read: slices.Clone(fullView.Read), Write: slices.Clone(fullView.Write)}
}

// ChildPrefix returns the write prefix of a sub-agent instance under parent:
// parent + "agents/<name>/<instance>/".
func ChildPrefix(parent, name, instance string) (string, error) {
	for _, s := range []string{name, instance} {
		if s == "" || strings.ContainsAny(s, "/") || !utf8.ValidString(s) {
			return "", agentErrors.Newf(agentErrors.KindInvalidInput, "子 Agent 名称与实例须非空且不含 /：%q", s)
		}
	}
	return parent + AgentsSegment + name + "/" + instance + "/", nil
}

// longest 返回 prefixes 中 key 所命中的最长前缀。
func longest(prefixes []string, key string) (string, bool) {
	best, found := "", false
	for _, p := range prefixes {
		if strings.HasPrefix(key, p) && (!found || len(p) > len(best)) {
			best, found = p, true
		}
	}
	return best, found
}

func (v View) canRead(key string) bool {
	_, ok := longest(v.Read, key)
	return ok
}

func (v View) canWrite(key string) bool {
	w, ok := longest(v.Write, key)
	return ok && !strings.HasPrefix(key, w+AgentsSegment)
}

// keepsNested 要求 p 之下更长的当前写前缀都留在 next 中：丢掉它们会让其 agents/ 保留区回落到 p 而变得可写。
func (v View) keepsNested(p string, next []string) bool {
	for _, w := range v.Write {
		if len(w) > len(p) && strings.HasPrefix(w, p) && !slices.Contains(next, w) {
			return false
		}
	}
	return true
}

// isChildPrefix 判断 p 是否恰为某个写前缀下的 agents/<名>/<实例>/。
func (v View) isChildPrefix(p string) bool {
	for _, w := range v.Write {
		rest, ok := strings.CutPrefix(p, w+AgentsSegment)
		if !ok {
			continue
		}
		if name, inst, ok := strings.Cut(strings.TrimSuffix(rest, "/"), "/"); ok && name != "" && inst != "" && !strings.Contains(inst, "/") {
			return true
		}
	}
	return false
}

const (
	maxKeyBytes     = 256
	maxRefs         = 16
	maxLocatorBytes = 1024
)

// CheckKey reports whether key is a valid entry key: 1 to 256 bytes of UTF-8
// without control characters (C0, DEL and C1), not starting or ending with "/" and without
// "//". Hosts call it to reject a key before an approval or other step that
// precedes the write. The error is of kind KindInvalidInput.
func CheckKey(key string) error {
	bad := key == "" || len(key) > maxKeyBytes || !utf8.ValidString(key) ||
		strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") || strings.Contains(key, "//") ||
		strings.ContainsFunc(key, unicode.IsControl)
	if bad {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "键 %q 无效：须为 1-%d 字节的 UTF-8，不含控制字符，不以 / 开头或结尾，不含 //", key, maxKeyBytes)
	}
	return nil
}

// checkWriteKey 拒绝非法 UTF-8：写入 JSON 后会变成替换字符，重试时账本永远对不上。
func checkWriteKey(key string) error {
	if !utf8.ValidString(key) {
		return agentErrors.New(agentErrors.KindInvalidInput, "WriteKey 须为 UTF-8")
	}
	return nil
}

func checkPut(p Put) (ClassSpec, error) {
	spec, ok := classes[p.Class]
	if !ok {
		return spec, agentErrors.Newf(agentErrors.KindInvalidInput, "未知分类 %q", p.Class)
	}
	if err := CheckKey(p.Key); err != nil {
		return spec, err
	}
	if !utf8.ValidString(p.Body) {
		return spec, agentErrors.New(agentErrors.KindInvalidInput, "正文须为 UTF-8")
	}
	if err := checkWriteKey(p.WriteKey); err != nil {
		return spec, err
	}
	if len(p.Body) > spec.MaxBody {
		return spec, agentErrors.Newf(agentErrors.KindInvalidInput, "%s 正文 %d 字节，超过上限 %d", p.Class, len(p.Body), spec.MaxBody)
	}
	if spec.RequireRefs && len(p.Refs) == 0 {
		return spec, agentErrors.Newf(agentErrors.KindInvalidInput, "%s 至少需要一个引用", p.Class)
	}
	if len(p.Refs) > maxRefs {
		return spec, agentErrors.Newf(agentErrors.KindInvalidInput, "引用 %d 个，超过上限 %d", len(p.Refs), maxRefs)
	}
	for _, ref := range p.Refs {
		if err := checkRef(ref); err != nil {
			return spec, err
		}
	}
	if len(p.Supersedes) > maxLocatorBytes {
		return spec, agentErrors.Newf(agentErrors.KindInvalidInput, "supersedes 超过 %d 字节", maxLocatorBytes)
	}
	if p.Supersedes != "" {
		key, _, err := splitVersion(p.Supersedes)
		if err == nil {
			err = CheckKey(key)
		}
		if err != nil {
			return spec, err
		}
	}
	return spec, nil
}

func checkRef(ref Ref) error {
	if ref.Locator == "" || len(ref.Locator) > maxLocatorBytes || !utf8.ValidString(ref.Locator) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "引用 locator 须为 1-%d 字节的 UTF-8", maxLocatorBytes)
	}
	if ref.SHA256 != "" && !isSHA256(ref.SHA256) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "引用 %q 的 sha256 须为 64 位十六进制", ref.Locator)
	}
	switch ref.Kind {
	case RefSpill, RefContextResult, RefURL:
		return nil
	case RefFile:
		if !isSHA256(ref.SHA256) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "文件引用 %q 需要 64 位十六进制的 sha256", ref.Locator)
		}
		return nil
	case RefEntry:
		if _, _, _, err := parseEntryLocator(ref.Locator); err != nil {
			return err
		}
		if !isSHA256(ref.SHA256) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "条目引用 %q 需要目标的 digest", ref.Locator)
		}
		return nil
	}
	return agentErrors.Newf(agentErrors.KindInvalidInput, "未知引用类型 %q", ref.Kind)
}

// EntryLocator formats the locator of an entry Ref.
func EntryLocator(c Class, key string, version int64) string {
	return string(c) + "/" + key + "@" + strconv.FormatInt(version, 10)
}

func parseEntryLocator(loc string) (Class, string, int64, error) {
	classKey, version, err := splitVersion(loc)
	if err != nil {
		return "", "", 0, err
	}
	c, key, ok := strings.Cut(classKey, "/")
	if _, known := classes[Class(c)]; !ok || !known || CheckKey(key) != nil {
		return "", "", 0, agentErrors.Newf(agentErrors.KindInvalidInput, "条目引用 %q 须为 class/key@version", loc)
	}
	return Class(c), key, version, nil
}

func splitVersion(s string) (string, int64, error) {
	i := strings.LastIndexByte(s, '@')
	if i <= 0 {
		return "", 0, agentErrors.Newf(agentErrors.KindInvalidInput, "%q 须以 @version 结尾", s)
	}
	v, err := strconv.ParseInt(s[i+1:], 10, 64)
	if err != nil || v < 1 {
		return "", 0, agentErrors.Newf(agentErrors.KindInvalidInput, "%q 的版本须为正整数", s)
	}
	return s[:i], v, nil
}

func isSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func isSystemKey(spec ClassSpec, key string) bool {
	last := key[strings.LastIndexByte(key, '/')+1:]
	return slices.Contains(spec.SystemKeys, last)
}
