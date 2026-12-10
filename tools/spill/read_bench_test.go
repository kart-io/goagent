package spill

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// BenchmarkReadSpill 比较整文件读入后分页（原实现）与流式分页读取一页 50 行的耗时与内存，
// 文件约 8 MiB，分中文文本加 UUID 与随机十六进制（低压缩率）两组。
func BenchmarkReadSpill(b *testing.B) {
	datasets := map[string]func(i int) string{
		"中文加UUID": func(i int) string {
			return fmt.Sprintf("第 %d 条记录：用户反馈订单支付后状态未更新，请求编号 %s，处理结果待确认", i, rand.Text())
		},
		"随机十六进制": func(int) string {
			buf := make([]byte, 64)
			_, _ = rand.Read(buf)
			return hex.EncodeToString(buf)
		},
	}
	for dname, gen := range datasets {
		dir := b.TempDir()
		cfg := Config{MaxBytes: 64 << 10, MaxLineRunes: 2000}
		s, err := NewWithConfig(dir, cfg)
		if err != nil {
			b.Fatal(err)
		}
		sd := sessionDir("s")
		if err := os.MkdirAll(filepath.Join(dir, sd), 0o700); err != nil {
			b.Fatal(err)
		}
		var sb strings.Builder
		for i := 0; sb.Len() < 8<<20; i++ {
			sb.WriteString(gen(i) + "\n")
		}
		name := sd + "/big.txt"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(sb.String()), 0o600); err != nil {
			b.Fatal(err)
		}
		total := strings.Count(sb.String(), "\n")
		tool := s.ReadTool()
		ctx := tools.WithSessionID(context.Background(), "s")
		for _, offset := range []int{1, total / 2} {
			b.Run(fmt.Sprintf("%s/offset=%d/整文件", dname, offset), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					data, err := os.ReadFile(filepath.Join(dir, name))
					if err != nil {
						b.Fatal(err)
					}
					_ = referenceRead(cfg, name, string(data), offset, 50)
				}
			})
			b.Run(fmt.Sprintf("%s/offset=%d/流式", dname, offset), func(b *testing.B) {
				b.ReportAllocs()
				args := &interfaces.ToolInput{Args: map[string]any{"path": name, "offset": offset, "limit": 50}}
				for b.Loop() {
					if _, err := tool.Invoke(ctx, args); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
