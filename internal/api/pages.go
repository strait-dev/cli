package api

import (
	"context"
	"iter"
)

// Page is one answer of a list operation: the items, and where the next page starts.
type Page[T any] struct {
	Items      []T
	HasMore    bool
	NextCursor string
}

// maxPages stops a server that never ends its pages.
const maxPages = 10000

// Pages iterates over every item of a list operation, one request per page,
// following next_cursor while has_more is true. fetch makes the request for a
// cursor, which is empty for the first page, and adapts the generated answer:
//
//	api.Pages(ctx, func(ctx context.Context, cursor string) (api.Page[gen.RunSummary], error) {
//		params := &gen.ListRunsParams{Cursor: api.Ptr(cursor)}
//		res, err := c.ListRunsWithResponse(ctx, params)
//		if err != nil {
//			return api.Page[gen.RunSummary]{}, err
//		}
//		return api.Page[gen.RunSummary]{Items: res.JSON200.Data, HasMore: res.JSON200.HasMore, NextCursor: api.Deref(res.JSON200.NextCursor)}, nil
//	})
//
// The sequence ends after the first error, which it yields.
func Pages[T any](ctx context.Context, fetch func(ctx context.Context, cursor string) (Page[T], error)) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var zero T
		cursor := ""
		for range maxPages {
			page, err := fetchPage(ctx, fetch, cursor)
			if err != nil {
				yield(zero, err)
				return
			}
			if !yieldAll(page.Items, yield) {
				return
			}
			next, more := nextCursor(page.HasMore, page.NextCursor, cursor)
			if !more {
				return
			}
			cursor = next
		}
	}
}

// yieldAll yields every item, and reports false when yield asked to stop.
func yieldAll[T any](items []T, yield func(T, error) bool) bool {
	for _, item := range items {
		if !yield(item, nil) {
			return false
		}
	}
	return true
}

// nextCursor is the cursor of the page after the current one. more is false on the
// last page, and on a server that repeats the cursor it was given.
func nextCursor(hasMore bool, next, current string) (cursor string, more bool) {
	if !hasMore || next == "" || next == current {
		return "", false
	}
	return next, true
}

// fetchPage fetches one page, unless the context is already done.
func fetchPage[T any](ctx context.Context, fetch func(ctx context.Context, cursor string) (Page[T], error), cursor string) (Page[T], error) {
	if err := ctx.Err(); err != nil {
		return Page[T]{}, err
	}
	return fetch(ctx, cursor)
}

// Collect reads a sequence of Pages into a slice, and stops at limit items when
// limit is positive. It returns the items read before an error.
func Collect[T any](seq iter.Seq2[T, error], limit int) ([]T, error) {
	var out []T
	for item, err := range seq {
		if err != nil {
			return out, err
		}
		out = append(out, item)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// Ptr returns a pointer to v, or nil when v is the zero value of a string, which is how an
// optional query parameter such as a first-page cursor is left out.
func Ptr(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// Deref returns what p points to, or the zero value when p is nil.
func Deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
