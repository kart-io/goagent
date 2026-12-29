// Package skills 提供与 Agent 执行和装配无关的只读本地技能目录。
// 调用方决定来源、顺序、授权与提示词；本包不执行技能中的脚本或工具声明。
package skills

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/kart-io/goagent/codec/yaml"
	"github.com/kart-io/goagent/constants"
	agenterrors "github.com/kart-io/goagent/errors"
)

// Metadata 是技能目录项。Attributes 对应 frontmatter 的 metadata；Version
// 来自 metadata.version，仅为作者声明。AllowedTools 和 DisableModelInvocation
// 是提供给宿主的信息，不会授予权限或自动过滤 Catalog。
type Metadata struct {
	Name                   string            `json:"name"`
	Description            string            `json:"description"`
	License                string            `json:"license,omitempty"`
	Compatibility          string            `json:"compatibility,omitempty"`
	Attributes             map[string]string `json:"metadata,omitempty"`
	AllowedTools           string            `json:"allowed-tools,omitempty"`
	DisableModelInvocation bool              `json:"disable-model-invocation,omitempty"`
	// Source 是发现时 SKILL.md 的路径，仅用于追踪；读取始终使用持有的目录句柄。
	Source  string `json:"source,omitempty"`
	Version string `json:"version,omitempty"`
	// Digest 是原始 SKILL.md 全文的 SHA-256 十六进制摘要，不包含附属文件。
	Digest string `json:"digest"`
}

// Skill 是一份技能说明。Parse 不扫描文件，Files 仅由 Catalog.Load 填充，
// 文件名使用相对技能目录的斜线分隔路径，按字典序排列。
type Skill struct {
	Metadata Metadata `json:"metadata"`
	Body     string   `json:"body"`
	Files    []string `json:"files"`
}

var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Parse 解析带 YAML frontmatter 的 UTF-8 SKILL.md，支持 BOM、LF 与 CRLF。
// 名称、描述和兼容性说明按 Agent Skills 格式校验；未知扩展字段被忽略。
// 正文去除首尾空白，摘要仍覆盖输入原文。目录名匹配由 Discover 校验。
func Parse(data []byte) (Skill, error) {
	return parse(data, constants.SkillMaxDocumentBytes, maxDescriptionChars)
}

const (
	maxDescriptionChars = 1024
	// frontmatterExpansion 是 yaml.DecodeMapping 对不含别名与大指数的文本每字节估算的上界。
	frontmatterExpansion = 16
)

func parse(data []byte, maxBytes int64, maxDescription int) (Skill, error) {
	if int64(len(data)) > maxBytes {
		return Skill{}, agenterrors.New(agenterrors.KindInvalidInput, "SKILL.md exceeds document byte limit")
	}
	if !utf8.Valid(data) {
		return Skill{}, agenterrors.New(agenterrors.KindInvalidInput, "SKILL.md must be UTF-8")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	first, rest, ok := bytes.Cut(data, []byte("\n"))
	if !ok || !delimiter(first) {
		return Skill{}, agenterrors.New(agenterrors.KindInvalidInput, "缺少 YAML frontmatter")
	}
	end, body := -1, []byte(nil)
	for offset := 0; offset < len(rest); {
		line, tail, newline := bytes.Cut(rest[offset:], []byte("\n"))
		if delimiter(line) {
			end, body = offset, tail
			break
		}
		if !newline {
			break
		}
		offset += len(line) + 1
	}
	if end < 0 {
		return Skill{}, agenterrors.New(agenterrors.KindInvalidInput, "frontmatter 未结束")
	}
	// 展开预算与文件上限无关：默认 1 MiB；放开文件上限后只随 frontmatter 自身长度增长，使不含别名的大文档可用
	// （其每字节估算不超过 frontmatterExpansion），而别名放大仍受约束。
	budget := max(constants.SkillMaxDocumentBytes, min(maxBytes, int64(end)*frontmatterExpansion))
	fields, err := yaml.DecodeMapping(rest[:end], int(min(budget, math.MaxInt32)))
	if err != nil {
		return Skill{}, agenterrors.Wrap(err, agenterrors.KindInvalidInput, "invalid skill frontmatter")
	}
	front, err := parseMetadata(fields)
	if err != nil {
		return Skill{}, err
	}
	if len(front.Name) > 64 || !namePattern.MatchString(front.Name) {
		return Skill{}, agenterrors.Newf(agenterrors.KindInvalidInput, "name %q 须为 1–64 个小写字母、数字与单连字符", front.Name)
	}
	description := strings.TrimSpace(front.Description)
	if n := utf8.RuneCountInString(description); n == 0 || n > maxDescription {
		return Skill{}, agenterrors.Newf(agenterrors.KindInvalidInput, "description 须为 1–%d 个字符", maxDescription)
	}
	if _, exists := fields["compatibility"]; exists {
		front.Compatibility = strings.TrimSpace(front.Compatibility)
		if n := utf8.RuneCountInString(front.Compatibility); n == 0 || n > 500 {
			return Skill{}, agenterrors.New(agenterrors.KindInvalidInput, "compatibility 须为 1–500 个字符")
		}
	}
	front.Description, front.Digest = description, digest
	return Skill{
		Metadata: front, Body: strings.TrimSpace(string(body)),
	}, nil
}

func parseMetadata(fields map[string]any) (Metadata, error) {
	var m Metadata
	for _, field := range []struct {
		name string
		dest *string
	}{
		{"name", &m.Name},
		{"description", &m.Description},
		{"license", &m.License},
		{"compatibility", &m.Compatibility},
		{"allowed-tools", &m.AllowedTools},
	} {
		if value, exists := fields[field.name]; exists {
			text, ok := value.(string)
			if !ok {
				return Metadata{}, agenterrors.Newf(agenterrors.KindInvalidInput, "%s must be a string", field.name)
			}
			*field.dest = text
		}
	}
	if value, exists := fields["disable-model-invocation"]; exists {
		flag, ok := value.(bool)
		if !ok {
			return Metadata{}, agenterrors.New(agenterrors.KindInvalidInput, "disable-model-invocation must be a boolean")
		}
		m.DisableModelInvocation = flag
	}
	if value, exists := fields["metadata"]; exists {
		attributes, ok := value.(map[string]any)
		if !ok {
			return Metadata{}, agenterrors.New(agenterrors.KindInvalidInput, "metadata must be a string-to-string mapping")
		}
		m.Attributes = make(map[string]string, len(attributes))
		for key, value := range attributes {
			text, ok := value.(string)
			if !ok {
				return Metadata{}, agenterrors.Newf(agenterrors.KindInvalidInput, "metadata.%s must be a string", key)
			}
			m.Attributes[key] = text
		}
	}
	m.Version = m.Attributes["version"]
	return m, nil
}

func delimiter(line []byte) bool {
	return string(bytes.TrimRight(line, "\r\t ")) == "---"
}

func cloneMetadata(m Metadata) Metadata {
	m.Attributes = maps.Clone(m.Attributes)
	return m
}
