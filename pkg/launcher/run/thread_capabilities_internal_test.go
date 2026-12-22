package run

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestReadThreadCapabilities checks that the reader covers every thread.
//
// Removal test: remove the comparison of the threads, and the rows of a thread
// that differs pass.
func TestReadThreadCapabilities(t *testing.T) {
	t.Parallel()

	const (
		empty = "CapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapAmb:\t0000000000000000\nNoNewPrivs:\t1\n"
		chown = "CapPrm:\t0000000000000001\nCapEff:\t0000000000000001\nCapAmb:\t0000000000000000\nNoNewPrivs:\t1\n"
		// ended is a thread with no status file: it ended after the list.
		ended = ""
	)

	for _, tt := range []struct {
		name    string
		threads map[string]string
		want    error
	}{
		{"the same sets", map[string]string{"10": empty, "11": empty}, nil},
		{"a thread ended", map[string]string{"10": empty, "11": ended}, nil},
		{"the last thread differs", map[string]string{"10": empty, "11": empty, "12": chown}, ErrThreadCapabilities},
		{"the first thread differs", map[string]string{"10": chown, "11": empty}, ErrThreadCapabilities},
		{"no thread", map[string]string{"10": ended}, ErrThreadCapabilities},
		{"a status that is not valid", map[string]string{"10": empty, "11": "Name:\tx\n"}, runner.ErrCapabilityStatus},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tasks := fstest.MapFS{}

			for id, status := range tt.threads {
				tasks[id] = &fstest.MapFile{Data: nil, Mode: fs.ModeDir, ModTime: time.Time{}, Sys: nil}

				if status != ended {
					tasks[id+"/status"] = &fstest.MapFile{
						Data:    []byte(status),
						Mode:    0o444,
						ModTime: time.Time{},
						Sys:     nil,
					}
				}
			}

			sets, err := readThreadCapabilities(tasks)
			if !errors.Is(err, tt.want) || sets.Permitted != 0 {
				t.Fatalf("sets = %+v, %v, want empty sets and %v", sets, err, tt.want)
			}
		})
	}
}
