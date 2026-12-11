package curation

import "context"

type authorKey struct{}

// WithAuthor returns a context carrying the person (or agent for a person) a request acts
// as: the CLI sets it from FT_REVIEWER, the module from the verified token.
func WithAuthor(ctx context.Context, a Author) context.Context {
	return context.WithValue(ctx, authorKey{}, a)
}

// AuthorFrom returns the context's author, and whether it has one.
func AuthorFrom(ctx context.Context) (Author, bool) {
	a, ok := ctx.Value(authorKey{}).(Author)
	return a, ok
}
