//go:build !cgo

package transform

import "context"

// Available reports whether this binary includes DuckDB.
const Available = false

// Engine is unavailable without CGO.
type Engine struct{}

// Open always fails with ErrUnavailable in binaries built without CGO.
func Open(Options) (*Engine, error) { return nil, ErrUnavailable }

// Close implements the CGO Engine API.
func (*Engine) Close() error { return nil }

// Version implements the CGO Engine API.
func (*Engine) Version(context.Context) (string, error) { return "", ErrUnavailable }

// BuildCURPeriod implements the CGO Engine API.
func (*Engine) BuildCURPeriod(context.Context, CURInput) (CURResult, error) {
	return CURResult{}, ErrUnavailable
}

// BuildPeriod implements the CGO Engine API.
func (*Engine) BuildPeriod(context.Context, Input) (Result, error) {
	return Result{}, ErrUnavailable
}
