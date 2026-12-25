package httpclient

import (
	"fmt"
	"sync"
	"testing"
)

// K-14：缓存客户端并发调用 SetHeader/SetHeaders/SetDebug/Config/R 不得触发数据竞争。
func TestGetOrCreateClientConcurrentMutationIsRaceFree(t *testing.T) {
	ClearCache()
	cfg := &Config{BaseURL: "https://race.example.com", Headers: map[string]string{"X-Init": "1"}}
	c1 := GetOrCreateClient(cfg)
	c2 := GetOrCreateClient(cfg)

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			c := c1
			if id%2 == 1 {
				c = c2
			}
			for j := range 20 {
				c.SetHeader("X-Worker", fmt.Sprintf("%d-%d", id, j))
				c.SetHeaders(map[string]string{"X-Batch": fmt.Sprintf("%d", j)})
				c.SetDebug(j%2 == 0)
				_ = c.Config()
				_ = c.R()
			}
		}(i)
	}
	wg.Wait()
}
