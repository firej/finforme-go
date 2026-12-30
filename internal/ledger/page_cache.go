package ledger

import (
	"fmt"
	"sync"

	"github.com/evbogdanov/finforme/internal/amount"
)

// A Store shares immutable page indexes across requests. Keep a bounded FIFO,
// never holding its lock during a database read. Oversized indexes are skipped.
const (
	maxPageIndexes = 16
	maxPageBlocks  = 8192
)

type pageKey struct {
	user, account, revision int64
	filter                  PageFilter
}

type pageCache struct {
	mu      sync.Mutex
	entries []*pageIndex
	blocks  int
}

type pageIndex struct {
	key     pageKey
	stats   PageStats
	closing amount.Value
	blocks  []*pageBlock
	gap     bool
}

// before includes all preceding postings in display order. A filtered page
// also needs a fresh snapshot after each run of omitted transactions.
type pageBlock struct {
	ids    [PageSize]int64
	before amount.Sum
	gaps   map[int]amount.Sum
}

func (c *pageCache) get(key pageKey) *pageIndex {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, index := range c.entries {
		if index.key == key {
			return index
		}
	}
	return nil
}

func (c *pageCache) put(index *pageIndex) {
	if len(index.blocks) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, existing := range c.entries {
		if existing.key == index.key {
			return
		}
	}
	for len(c.entries) >= maxPageIndexes || c.blocks+len(index.blocks) > maxPageBlocks {
		c.blocks -= len(c.entries[0].blocks)
		c.entries[0] = nil
		c.entries = c.entries[1:]
	}
	c.entries = append(c.entries, index)
	c.blocks += len(index.blocks)
}

func (idx *pageIndex) observe(pos int, id int64, visible bool, before amount.Sum) {
	if !visible {
		idx.gap = true
		return
	}
	if pos >= maxPageBlocks*PageSize {
		idx.blocks = nil
		return
	}
	i := pos % PageSize
	if i == 0 {
		idx.blocks = append(idx.blocks, &pageBlock{before: before})
	}
	block := idx.blocks[pos/PageSize]
	block.ids[i] = id
	if i != 0 && idx.gap {
		if block.gaps == nil {
			block.gaps = make(map[int]amount.Sum)
		}
		block.gaps[i] = before
	}
	idx.gap = false
}

// A scan either builds a new index or reads a window from an immutable one.
// Unaligned offsets need at most one extra partial page to recover the balance.
type pageWindow struct {
	build, cached *pageIndex
	start, end    int
}

func (c *pageCache) window(key pageKey, f PageFilter, stats *PageStats) pageWindow {
	key.filter = f
	key.filter.Offset, key.filter.Focus = 0, 0
	if key.filter.Sort != "asc" {
		key.filter.Sort = "desc"
	}
	if f.Focus <= 0 {
		if index := c.get(key); index != nil {
			*stats = index.stats
			stats.Offset = f.Offset
			if stats.Offset >= stats.Total {
				stats.Offset = (stats.Total - 1) / PageSize * PageSize
			}
			return pageWindow{cached: index, start: stats.Offset / PageSize * PageSize, end: min(stats.Total, stats.Offset+PageSize)}
		}
	}
	return pageWindow{build: &pageIndex{key: key}}
}

func (w pageWindow) checkpoint(pos int, id int64, visible bool, running *amount.Sum) error {
	if w.cached == nil {
		if w.build != nil {
			w.build.observe(pos, id, visible, *running)
		}
		return nil
	}
	pos += w.start
	if pos >= w.end {
		return fmt.Errorf("unexpected journal row")
	}
	block := w.cached.blocks[pos/PageSize]
	i := pos % PageSize
	if block.ids[i] != id {
		return fmt.Errorf("journal page order changed")
	}
	if i == 0 {
		*running = block.before
	} else if before, ok := block.gaps[i]; ok {
		*running = before
	}
	return nil
}
