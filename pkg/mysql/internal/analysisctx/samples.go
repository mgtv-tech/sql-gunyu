package analysisctx

import "context"

type sharedSamplesKey struct{}

var sharedSamplesMarker = new(bool)

// WithSharedSamples marks an Agent-owned context whose built-in analysis may
// borrow immutable cached sample rows.
func WithSharedSamples(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, sharedSamplesKey{}, sharedSamplesMarker)
}

// SharesSamples reports whether the context is marked for read-only borrowing.
func SharesSamples(ctx context.Context) bool {
	return ctx != nil && ctx.Value(sharedSamplesKey{}) == sharedSamplesMarker
}
