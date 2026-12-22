package relay

import (
	"context"
	"errors"
	"io"
	"sync"

	"rmcsv/internal/wire"
)

type searchRequest struct {
	index   int
	numbers []int
}

const notebookWindow = 16

type notebookGroup struct {
	keys  []cacheKey
	docs  []*chatDocument
	size  int64
	pages int
}

var errNotebookGroup = errors.New("retry notebook text separately")

// On broad searches, share a worker startup across small notebooks in
// the next window. Only full documents already admitted by scanText are
// eligible. A scoped page read must never prefetch unrelated pages.
func (m *mcpService) primeNotebookText(ctx context.Context, s *sharedView, requests []searchRequest, source string) error {
	if len(requests) < 3 || len(requests) > notebookWindow || !s.All || !s.Ready || ctx.Err() != nil {
		return nil
	}
	var a, b notebookGroup
	for _, r := range requests {
		d := &s.Documents[r.index]
		if len(r.numbers) > 0 || d.Kind != "notebook" || d.PageCount < 1 {
			continue
		}
		if source != "document" && s.InkReset == s.inkReset {
			if _, ok := m.cache.lookup(s.documentKey(d, "text")); ok {
				continue
			}
		}
		key := s.documentKey(d, "sourceText")
		if _, ok := m.cache.lookup(key); ok {
			continue
		}
		bytes := renderBytes(d)
		if bytes > 16<<20 || sharedFile(d, ".pdf") != nil {
			continue
		}
		if a.size > b.size {
			a, b = b, a
		}
		if a.size+bytes > 16<<20 || a.pages+d.PageCount > 4096 {
			continue
		}
		a.size += bytes
		a.pages += d.PageCount
		a.keys = append(a.keys, key)
		a.docs = append(a.docs, d)
	}
	if len(a.keys)+len(b.keys) < 3 {
		return nil
	}
	// Small searches fit in one startup. Split larger windows across
	// two slots without taking the third away from interactive reads.
	var first, second error
	if a.pages+b.pages <= 4096 && a.size+b.size <= 16<<20 &&
		(a.size+b.size <= 6<<20 || len(a.keys) < 2 || len(b.keys) < 2) {
		a.keys = append(a.keys, b.keys...)
		a.docs = append(a.docs, b.docs...)
		first = m.cacheNotebookGroup(ctx, s, a)
	} else if len(a.keys) >= 2 && len(b.keys) >= 2 {
		var jobs sync.WaitGroup
		jobs.Go(func() { second = m.cacheNotebookGroup(ctx, s, b) })
		first = m.cacheNotebookGroup(ctx, s, a)
		jobs.Wait()
	}
	// A manual share change cancels pending cache work. Before retrying
	// individual books, check that the caller still has this snapshot.
	if (first != nil || second != nil) && ctx.Err() == nil {
		return m.authorizeView(s)
	}
	return nil
}

func (m *mcpService) cacheNotebookGroup(ctx context.Context, s *sharedView, g notebookGroup) error {
	// This is only a warm-up. Cached results use the regular per-document
	// keys. On failure the scan will process the books individually.
	_, err := m.cache.many(ctx, g.keys, func(ctx context.Context, missing []int) ([]cacheValue, error) {
		if len(missing) < 2 {
			return nil, errNotebookGroup
		}
		input := renderInput{Action: "notebooks"}
		var bodies []wire.MCPFile
		for _, i := range missing {
			d := g.docs[i]
			book := renderInput{ID: d.ID, Action: "text"}
			files, _, err := renderFiles(&book, d.Files, nil)
			if err != nil {
				return nil, errNotebookGroup
			}
			for _, f := range files {
				book.Files = append(book.Files, renderFile{f.Path, f.Size})
			}
			bodies = append(bodies, files...)
			input.Books = append(input.Books, book)
		}
		result, err := m.invokeRenderer(ctx, input, func(ctx context.Context, w io.Writer) error {
			for _, file := range bodies {
				if err := m.writeSharedFile(ctx, s, file, w); err != nil {
					return err
				}
			}
			return nil
		})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, errNotebookGroup
		}
		values := make([]cacheValue, len(missing))
		for j, i := range missing {
			book := result.Books[j]
			if book.Count != g.docs[i].PageCount {
				return nil, errNotebookGroup
			}
			values[j] = cacheValue{book, book.textBytes()}
		}
		return values, nil
	})
	return err
}
