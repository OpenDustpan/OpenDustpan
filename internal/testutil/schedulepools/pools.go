// Package schedulepools supplies the pool store for schedule save tests.
package schedulepools

import (
	"context"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// Store records pool reads during one save.
type Store struct {
	runner.PoolStore

	Rows   []runner.Pool
	Err    error
	Reads  []namespace.Name
	OnRead func()
}

// New supplies one jobs pool for acme.
func New() *Store {
	var p runner.Pool
	p.ID, p.Name, p.Namespace, p.Purpose = "rp-ci", "ci", "acme", runner.PurposeJobs
	return &Store{PoolStore: nil, Rows: []runner.Pool{p}, Err: nil, Reads: nil, OnRead: nil}
}

// Pools also returns rows on error to test a partial read.
func (s *Store) Pools(_ context.Context, ns namespace.Name) ([]runner.Pool, error) {
	s.Reads = append(s.Reads, ns)
	if s.OnRead != nil {
		s.OnRead()
	}
	return s.Rows, s.Err
}
