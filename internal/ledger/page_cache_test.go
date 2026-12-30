package ledger

import (
	"sync"
	"testing"

	"github.com/evbogdanov/finforme/internal/amount"
)

func TestPageCacheLimits(t *testing.T) {
	var cache pageCache
	add := func(id int64, blocks int) {
		cache.put(&pageIndex{key: pageKey{account: id}, blocks: make([]*pageBlock, blocks)})
	}
	for i := 1; i <= maxPageIndexes+1; i++ {
		add(int64(i), 1)
	}
	if len(cache.entries) != maxPageIndexes || cache.get(pageKey{account: 1}) != nil {
		t.Fatal("entry limit not enforced")
	}
	add(100, maxPageBlocks)
	if len(cache.entries) != 1 || cache.blocks != maxPageBlocks {
		t.Fatal("page limit not enforced")
	}

	// A partial index must never be published for an oversized book.
	var index pageIndex
	for i := 0; i <= maxPageBlocks*PageSize; i++ {
		index.observe(i, int64(i+1), true, amount.Sum{})
	}
	cache.put(&index)
	if cache.get(index.key) != nil {
		t.Fatal("published incomplete index")
	}
}

func TestPageCacheConcurrentPublication(t *testing.T) {
	var cache pageCache
	var wg sync.WaitGroup
	key := pageKey{user: 2, account: 5, revision: 10}
	for range 16 {
		wg.Go(func() {
			cache.put(&pageIndex{key: key, blocks: []*pageBlock{{}}})
			if cache.get(key) == nil {
				t.Error("missing index")
			}
		})
	}
	wg.Wait()
	if cache.blocks != 1 || len(cache.entries) != 1 {
		t.Fatal("duplicate indexes")
	}
	key.revision++
	if cache.get(key) != nil {
		t.Fatal("stale revision")
	}
}
