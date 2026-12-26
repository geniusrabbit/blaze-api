package gormlog

import "strings"

// defaultMaxRows limits the rows of one statement that are logged separately.
const defaultMaxRows = 1000

type config struct {
	strict  bool
	maxRows int
	ignored map[string]struct{}
	redact  map[string]struct{}
}

func newConfig(opts []Option) *config {
	cfg := &config{
		maxRows: defaultMaxRows,
		ignored: map[string]struct{}{},
		redact:  map[string]struct{}{},
	}
	for _, opt := range opts {
		opt(cfg)
	}
	return cfg
}

// Option configures the history log.
type Option func(*config)

// WithStrict makes the history mandatory: a change whose history can't be
// written fails and is rolled back. A statement outside of a transaction gets
// its own one. Without this option a history error is only logged.
func WithStrict() Option {
	return func(c *config) { c.strict = true }
}

// WithMaxRows sets how many rows of one update or delete are logged separately
// (1000 by default). A statement that affects more rows gets one summary entry
// with the number of rows and the assigned values.
func WithMaxRows(n int) Option {
	return func(c *config) {
		if n > 0 {
			c.maxRows = n
		}
	}
}

// WithIgnoredTables turns the history off for the tables, e.g. for sessions
// that are written on every request.
func WithIgnoredTables(tables ...string) Option {
	return func(c *config) {
		for _, table := range tables {
			c.ignored[table] = struct{}{}
		}
	}
}

// WithRedactedColumns adds columns whose values are never stored, in any
// table, e.g. "email". A change of such a column is still visible.
func WithRedactedColumns(columns ...string) Option {
	return func(c *config) {
		for _, column := range columns {
			c.redact[strings.ToLower(column)] = struct{}{}
		}
	}
}
