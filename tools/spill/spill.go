// Package spill writes oversized tool results to a host-provided directory and
// replaces the result passed to the model with a preview and a file name; the
// model reads it in segments with read_spill when needed. The directory is
// outside the workspace and is not affected by the workspace read-only mode or
// change tracking.
package spill

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/harness/env"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// Store is a spill directory. Spill files are grouped into per-session
// directories, one per session ID, and file names are made of the tool name and
// call ID.
type Store struct {
	fs  *env.LocalFS
	cfg Config
}

// Config sets when results spill and how much of them the model sees.
// MaxBytes is required: results whose text form exceeds it are spilled.
// PreviewRunes truncates the preview returned in place of a spilled result,
// MaxLineRunes truncates each line read_spill returns, and ReadLimitLines is
// how many lines read_spill returns when the model passes no limit; for all
// three, 0 means no truncation (read to the end). Whatever they are,
// read_spill output stays within MaxBytes, except that it always returns at
// least one line number with a cut line. Negative values are rejected.
type Config struct {
	MaxBytes       int
	PreviewRunes   int
	MaxLineRunes   int
	ReadLimitLines int
}

// New uses dir as the spill directory (creating it if missing); results whose
// text form exceeds maxBytes bytes are spilled. It keeps the preset preview of
// constants.SpillPreviewRunes runes, line cap of constants.SpillMaxLineRunes
// runes and default read of constants.DefaultSpillReadLimitLines lines; use
// NewWithConfig to choose them.
func New(dir string, maxBytes int) (*Store, error) {
	return NewWithConfig(dir, Config{
		MaxBytes:       maxBytes,
		PreviewRunes:   constants.SpillPreviewRunes,
		MaxLineRunes:   constants.SpillMaxLineRunes,
		ReadLimitLines: constants.DefaultSpillReadLimitLines,
	})
}

// NewWithConfig uses dir as the spill directory (creating it if missing).
func NewWithConfig(dir string, cfg Config) (*Store, error) {
	if cfg.MaxBytes <= 0 {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "spill max bytes must be positive")
	}
	if cfg.PreviewRunes < 0 || cfg.MaxLineRunes < 0 || cfg.ReadLimitLines < 0 {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "spill preview, line and read limits must not be negative")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	local, err := env.NewLocalFS(dir)
	if err != nil {
		return nil, err
	}
	return &Store{fs: local, cfg: cfg}, nil
}

// Dir returns the spill directory.
func (s *Store) Dir() string { return s.fs.Root() }

// Hook returns a post-call hook that applies to successful results of any
// tool except read_spill, whose output ReadTool already keeps within
// MaxBytes. When writing fails, it still returns the preview and does not
// return an error, so that a tool whose side effects already happened is not
// rerun because spilling failed; the reason is not shown to the model, as it
// may contain host paths.
func (s *Store) Hook() tools.PostHook {
	return func(ctx context.Context, call *tools.Call, out *interfaces.ToolOutput) (tools.PostDecision, error) {
		if !out.Success || call.Tool == constants.ToolReadSpill {
			return tools.PostDecision{}, nil
		}
		data, err := spillText(out.Result)
		if err != nil || len(data) <= s.cfg.MaxBytes {
			return tools.PostDecision{}, nil
		}
		preview, _ := cutRunes(string(data), s.cfg.PreviewRunes)
		if !utf8.ValidString(preview) {
			// 逐字节换成 U+FFFD，与按字符计数一致；预览已截短，转换开销有限。
			preview = string([]rune(preview))
		}
		result := map[string]any{"truncated": true, "bytes": len(data), "preview": preview}
		name, err := s.write(ctx, call, data)
		if err != nil {
			result["note"] = "the full result could not be saved; only the preview is available"
		} else {
			result["spill_path"] = name
			result["note"] = "the full result was saved to spill_path; read it with " + constants.ToolReadSpill + " using offset and limit"
		}
		replaced := *out
		replaced.Result = result
		return tools.PostDecision{Replace: &replaced}, nil
	}
}

func (s *Store) write(ctx context.Context, call *tools.Call, data []byte) (string, error) {
	id := call.CallID
	if id == "" {
		r, err := randomID()
		if err != nil {
			return "", err
		}
		id = r
	}
	// 文件名映射有损且 CallID 可能跨轮复用，只创建不覆盖：同名时换带随机后缀的名字，
	// 已交给模型的 spill_path 始终指向自己的内容。
	stem := fitName(sanitize(call.Tool)+"-"+sanitize(id), maxNameBytes-suffixBytes-len(".txt"))
	dir := sessionDirFor(ctx, call.SessionID)
	// 先以 0o700 建会话目录，LocalFS 按工作区惯例建的目录对其他用户可读。
	if err := os.MkdirAll(filepath.Join(s.Dir(), dir), 0o700); err != nil {
		return "", err
	}
	base := dir + "/" + stem
	name := base + ".txt"
	_, err := s.fs.WriteFile(ctx, name, data, env.WriteIntent{CreateIfAbsent: true, Perm: 0o600})
	if errors.Is(err, env.ErrExists) {
		r, rerr := randomID()
		if rerr != nil {
			return "", rerr
		}
		name = base + "-" + r + ".txt"
		_, err = s.fs.WriteFile(ctx, name, data, env.WriteIntent{CreateIfAbsent: true, Perm: 0o600})
	}
	if err != nil {
		return "", err
	}
	return name, nil
}

// maxNameBytes 是常见文件系统单个路径段的字节上限；文件名为随机后缀预留空间，碰撞后改名仍不超限。
const (
	maxNameBytes = 255
	suffixBytes  = len("-") + 16 // 碰撞时追加的 "-" 与 8 字节随机数的十六进制
)

// fitName 原样返回不超过 limit 字节的 s；更长时截到字符边界，再接上整段的哈希，截断后同前缀的不同名字仍可区分。
// limit 须不小于哈希部分的 17 字节，调用方只传上面的常量。
func fitName(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	tag := "-" + hex.EncodeToString(sum[:8])
	return truncate(s, limit-len(tag)) + tag
}

// sessionDirVersion 是会话目录名的版本段。升级前的目录名不含 "."，带版本段的目录名不会与之相同，
// 旧版留下的文件不会被新版会话读到；目录规则再变时换版本段。
const (
	sessionDirVersion       = "v1."
	scopedSessionDirVersion = "v2."
)

// sessionDirFor 在 ctx 带有 Principal（TenantID 或 Subject）时按租户+主体+会话隔离目录（v2.），
// 防止多租户共享同一 spill.Store 且 SessionID 碰撞时跨租户读取；无 Principal 时沿用 v1. 规则。
func sessionDirFor(ctx context.Context, id string) string {
	p, ok := interfaces.PrincipalFrom(ctx)
	if !ok || (p.TenantID == "" && p.Subject == "") {
		return sessionDir(id)
	}
	prefix := sanitizeSessionPrefix(id)
	material := fmt.Sprintf("%d:%s\x00%d:%s\x00%s", len(p.TenantID), p.TenantID, len(p.Subject), p.Subject, id)
	sum := sha256.Sum256([]byte(material))
	tag := "." + hex.EncodeToString(sum[:16])
	return scopedSessionDirVersion + truncate(prefix, maxNameBytes-len(scopedSessionDirVersion)-len(tag)) + tag
}

func sanitizeSessionPrefix(id string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case 'a' <= r && r <= 'z', '0' <= r && r <= '9', r == '_', r == '-':
			return r
		case 'A' <= r && r <= 'Z':
			return r + ('a' - 'A')
		default:
			return '_'
		}
	}, id)
}

// sessionDir 把会话 ID 映射为会话目录名，read_spill 据此只放行本会话的文件。目录名为版本段、可读前缀、"." 与原 ID
// 哈希的 32 位十六进制，只含小写 ASCII 字母、数字与 "_-."：大小写折叠与 Unicode 规范化对它都不起作用，
// 不同 ID 在大小写或规范化不敏感的文件系统上也落到不同目录。前缀只为便于排查，区分会话靠哈希。
func sessionDir(id string) string {
	prefix := sanitizeSessionPrefix(id)
	sum := sha256.Sum256([]byte(id))
	tag := "." + hex.EncodeToString(sum[:16])
	return sessionDirVersion + truncate(prefix, maxNameBytes-len(sessionDirVersion)-len(tag)) + tag
}

// truncate 把 s 截到不超过 n 字节的字符边界。
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// cutRunes 把 s 截到前 n 个字符，n 为 0 时不截；第二个返回值表示是否截断。不把整段转成 []rune。
func cutRunes(s string, n int) (string, bool) {
	if n <= 0 {
		return s, false
	}
	i := 0
	for idx := range s {
		if i == n {
			return s[:idx], true
		}
		i++
	}
	return s, false
}

// randomID 返回 8 字节随机数的十六进制形式；测试替换它来构造后缀再次碰撞。
var randomID = func() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Prune removes spill files whose modification time is more than olderThan
// ago. Files removed by someone else in the meantime are skipped, so several
// processes may prune a shared directory at the same time.
func (s *Store) Prune(olderThan time.Duration) error {
	// wallclock: 按文件 mtime 清理过期落盘文件。
	cutoff := time.Now().Add(-olderThan)
	// 遍历与删除都限定在 os.Root 内：遍历期间目录被换成符号链接也删不到目录外的文件。
	root, err := os.OpenRoot(s.Dir())
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return ignoreRemoved(p, err)
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return ignoreRemoved(p, err)
		}
		if info.ModTime().Before(cutoff) {
			return ignoreRemoved(p, root.Remove(p))
		}
		return nil
	})
}

// ignoreRemoved 忽略遍历期间条目被并发删除的错误；落盘目录自身（"."）消失仍要报告。
func ignoreRemoved(p string, err error) error {
	if p != "." && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// ReadTool returns the read_spill tool, which reads only spill files written
// in the caller's session: the session ID comes from ctx (see
// tools.SessionIDFrom), and calls without one share a single session.
func (s *Store) ReadTool() interfaces.Tool {
	limitDoc := "默认读到文件末尾"
	if s.cfg.ReadLimitLines > 0 {
		limitDoc = fmt.Sprintf("默认 %d", s.cfg.ReadLimitLines)
	}
	return tools.NewBaseTool(constants.ToolReadSpill,
		"读取被截断的工具结果的完整内容，path 为截断结果中的 spill_path。返回带行号的内容（格式为 行号<TAB>内容），用 offset 与 limit 分段读取。",
		fmt.Sprintf(`{
			"type": "object",
			"properties": {
				"path": {"type": "string", "description": "截断结果中的 spill_path"},
				"offset": {"type": "integer", "minimum": 1, "description": "起始行号，从 1 开始，默认 1"},
				"limit": {"type": "integer", "minimum": 1, "description": "最多读取的行数，%s"}
			},
			"required": ["path"],
			"additionalProperties": false
		}`, limitDoc),
		func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			name, _ := input.Args["path"].(string)
			offset, limit := intArg(input.Args["offset"], 1), intArg(input.Args["limit"], s.cfg.ReadLimitLines)
			if _, given := input.Args["limit"]; !given && limit == 0 {
				limit = math.MaxInt
			}
			if offset < 1 || limit < 1 {
				return tools.Rejected("offset and limit must be integers >= 1", nil), nil
			}
			notExist := tools.Rejected("spill file "+name+" does not exist (it may have been cleaned up)", nil)
			// 只接受本会话目录下 write 能写出的单个文件名，不做路径归一化：".."、多余路径段与绝对路径都可能绕回其他会话目录；
			// 含 NUL 或超长的名字会让系统调用报错并带出宿主绝对路径；写入中途的临时文件不以 .txt 结尾。
			// 拒绝与文件不存在同文，模型无法借此探测其他会话的文件。
			file, ok := strings.CutPrefix(name, sessionDirFor(ctx, tools.SessionIDFrom(ctx))+"/")
			if !ok || len(file) > maxNameBytes || !strings.HasSuffix(file, ".txt") || strings.ContainsAny(file, "/\\\x00") {
				return notExist, nil
			}
			// 会话目录或文件是符号链接时，解析后的真实路径与请求路径不同，可能指向其他会话。
			if rel, err := s.fs.Resolve(name); err != nil || rel != name {
				return notExist, nil
			}
			res, err := s.readPage(name, offset, limit)
			if errors.Is(err, fs.ErrNotExist) {
				return notExist, nil
			}
			if err != nil {
				// PathError 带宿主绝对路径，只保留底层原因。
				if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
					err = pe.Err
				}
				return nil, fmt.Errorf("read spill file %s: %w", name, err)
			}
			if offset > res.total {
				return tools.Rejected(fmt.Sprintf("offset %d exceeds total lines %d", offset, res.total), nil), nil
			}
			result := map[string]any{"path": name, "content": res.content, "start_line": offset, "end_line": res.end, "total_lines": res.total}
			if res.note != "" && res.end < res.total {
				result["note"] = res.note
			}
			return &interfaces.ToolOutput{Success: true, Result: result}, nil
		}).WithMetadata(interfaces.ToolMetadata{
		ReadOnly:        true,
		UntrustedOutput: true,
	})
}

type page struct {
	content    string
	end, total int
	note       string
}

// readPage 逐行流式读取 name 的 [offset, offset+limit) 行，只在内存中保留输出页与当前行的前缀，
// 其余行只计数：文件多大都不整份读入，也不受 LocalFS 的整文件读取上限约束。
// 行按 "\n" 切分，末尾的一个 "\n" 不另起一行，空文件算一行。
func (s *Store) readPage(name string, offset, limit int) (page, error) {
	root, err := os.OpenRoot(s.Dir())
	if err != nil {
		return page{}, err
	}
	defer func() { _ = root.Close() }()
	// 先 Lstat 再打开：FIFO 等非普通文件在打开时就可能阻塞。
	if info, err := root.Lstat(name); err != nil {
		return page{}, err
	} else if !info.Mode().IsRegular() {
		return page{}, errors.New("not a regular file")
	}
	f, err := root.Open(name)
	if err != nil {
		return page{}, err
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil {
		return page{}, err
	} else if !info.Mode().IsRegular() {
		return page{}, errors.New("not a regular file")
	}

	// 输出页一行的余量总小于 MaxBytes，达到 MaxBytes 字节的行无论是否按字符截断都会再按字节截到余量以内，
	// 只保留这么长的前缀结果不变。
	keep := s.cfg.MaxBytes
	r := bufio.NewReader(f)
	var sb strings.Builder
	var line []byte
	p := page{end: offset - 1}
	emitting := true
	for n := 1; ; n++ {
		want := emitting && n >= offset && n-offset < limit
		line = line[:0]
		var last bool
		read := 0
		for {
			chunk, err := r.ReadSlice('\n')
			read += len(chunk)
			if want && len(line) < keep {
				line = append(line, chunk[:min(len(chunk), keep-len(line))]...)
			}
			if err == nil {
				break
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if !errors.Is(err, io.EOF) {
				return page{}, err
			}
			last = true
			// 文件以换行结尾（或为空）时本行没有任何字节：它不是新的一行，空文件除外。
			// 不能只看最后一块：末行长度恰为缓冲区整数倍时，EOF 前的最后一块也是空的。
			if read == 0 && n > 1 {
				p.total = n - 1
				p.content = sb.String()
				return p, nil
			}
			break
		}
		if want {
			text := strings.TrimSuffix(string(line), "\n")
			if !s.appendLine(&sb, &p, n, text) {
				emitting = false
			}
		}
		if last {
			p.total = n
			p.content = sb.String()
			return p, nil
		}
	}
}

// appendLine 把第 n 行追加到输出，返回能否继续追加后续行。
// 输出不超过 MaxBytes：钩子不再落盘 read_spill 的结果，超出的部分由模型按 offset 续读。
// 单行就超出时截断这一行，否则模型永远读不到它之后的内容。
func (s *Store) appendLine(sb *strings.Builder, p *page, n int, line string) bool {
	if cut, ok := cutRunes(line, s.cfg.MaxLineRunes); ok {
		line = cut + "…"
	}
	prefix := fmt.Sprintf("%6d\t", n)
	if room := s.cfg.MaxBytes - sb.Len() - len(prefix) - len("\n"); len(line) > room {
		if sb.Len() > 0 {
			p.note = fmt.Sprintf("output reached the %d-byte limit; continue with offset %d", s.cfg.MaxBytes, n)
			return false
		}
		line = truncate(line, max(room-len("…"), 0)) + "…"
		p.note = fmt.Sprintf("line %d exceeds the %d-byte limit and was cut; continue with offset %d", n, s.cfg.MaxBytes, n+1)
		sb.WriteString(prefix + line + "\n")
		p.end = n
		return false
	}
	sb.WriteString(prefix + line + "\n")
	p.end = n
	return true
}

// intArg 接受 JSON 数字（float64、json.Number）与整数，缺省或无法解析时返回 def。
func intArg(v any, def int) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		if i, err := strconv.Atoi(n.String()); err == nil {
			return i
		}
		return 0
	}
	return def
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == '.' || r < ' ' {
			return '_'
		}
		return r
	}, s)
}

// spillText 把结果写成可按行读取的文本：字符串原样写出，map 的字符串字段按 "== 键 ==" 分节原样写出，
// 其余值写成缩进 JSON。原样写出避免长字符串被转义成一行而超出单行上限。
func spillText(result any) ([]byte, error) {
	switch v := result.(type) {
	case string:
		return []byte(v), nil
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var sb strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&sb, "== %s ==\n", k)
			if s, ok := v[k].(string); ok {
				sb.WriteString(s)
			} else {
				data, err := json.Marshal(v[k], json.Pretty)
				if err != nil {
					return nil, err
				}
				sb.Write(data)
			}
			sb.WriteString("\n")
		}
		return []byte(sb.String()), nil
	}
	return json.Marshal(result, json.Pretty)
}
