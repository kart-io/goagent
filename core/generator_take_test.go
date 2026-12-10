package core

import "testing"

// Take 只能向上游拉取 n 个元素，n ≤ 0 时一个都不拉。
func TestTakePullsExactlyN(t *testing.T) {
	tests := []struct {
		name       string
		n          int
		available  int
		wantPulled int
	}{
		{"取 3 个", 3, 10, 3},
		{"n 为 0", 0, 10, 0},
		{"n 为负", -1, 10, 0},
		{"上游不足", 5, 2, 2},
		{"恰好取完", 2, 2, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pulled := 0
			upstream := Generator[int](func(yield func(int, error) bool) {
				for i := 0; i < tt.available; i++ {
					pulled++
					if !yield(i, nil) {
						return
					}
				}
			})
			var got []int
			for v, err := range Take(upstream, tt.n) {
				if err != nil {
					t.Fatalf("意外错误: %v", err)
				}
				got = append(got, v)
			}
			if pulled != tt.wantPulled {
				t.Errorf("上游被拉取 %d 次，期望 %d", pulled, tt.wantPulled)
			}
			if len(got) != tt.wantPulled {
				t.Errorf("得到 %d 个元素，期望 %d", len(got), tt.wantPulled)
			}
		})
	}
}

// 下游提前停止时 Take 不再向上游拉取。
func TestTakeStopsWhenConsumerStops(t *testing.T) {
	pulled := 0
	upstream := Generator[int](func(yield func(int, error) bool) {
		for i := 0; i < 10; i++ {
			pulled++
			if !yield(i, nil) {
				return
			}
		}
	})
	for range Take(upstream, 5) {
		break
	}
	if pulled != 1 {
		t.Errorf("上游被拉取 %d 次，期望 1", pulled)
	}
}

// 上游无视 yield 返回的 false 继续推送时，Take 不能把元素转给已退出的下游循环。
func TestTakeIgnoresMisbehavingUpstream(t *testing.T) {
	upstream := Generator[int](func(yield func(int, error) bool) {
		for i := 0; i < 10; i++ {
			yield(i, nil)
		}
	})
	tests := []struct {
		name    string
		n       int
		breakAt int
		want    int
	}{
		{"取满 n 个", 3, -1, 3},
		{"下游提前 break", 5, 1, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := 0
			for v := range Take(upstream, tt.n) {
				got++
				if v == tt.breakAt {
					break
				}
			}
			if got != tt.want {
				t.Errorf("得到 %d 个元素，期望 %d", got, tt.want)
			}
		})
	}
}
