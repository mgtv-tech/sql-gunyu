package analysis

// RequestOptions contains behavior that is meaningful for every analysis
// engine. Connection, sampling, and provider settings belong to engine options.
type RequestOptions struct {
	Language          string
	OptimizationTrace bool
	DiagnosticDetails bool
}

// RequestOption configures one analysis request.
type RequestOption func(*RequestOptions)

// WithLanguage selects the response language for one request.
func WithLanguage(language string) RequestOption {
	return func(options *RequestOptions) {
		options.Language = language
	}
}

// WithOptimizationTrace controls whether an engine includes its supported
// optimization trace details.
func WithOptimizationTrace(enabled bool) RequestOption {
	return func(options *RequestOptions) {
		options.OptimizationTrace = enabled
	}
}

// WithDiagnosticDetails controls whether optional diagnostic details are
// included in the response.
func WithDiagnosticDetails(enabled bool) RequestOption {
	return func(options *RequestOptions) {
		options.DiagnosticDetails = enabled
	}
}

// ResolveRequestOptions applies options in order. Later options override
// earlier options for the same field.
func ResolveRequestOptions(options ...RequestOption) RequestOptions {
	resolved := RequestOptions{}
	for _, option := range options {
		if option != nil {
			option(&resolved)
		}
	}
	return resolved
}
