package compare

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"

	"opendustpan.org/opendustpan/soak"
)

// Errors of the soak adapter.
var (
	// ErrBadCSV means that the soak CSV does not have the expected shape.
	ErrBadCSV = errors.New("soak csv is not valid")
	// ErrTooFewSamples means that the soak run is too short for a slope.
	ErrTooFewSamples = errors.New("too few samples")
)

// noValue marks an empty field, as the package soak does: soak.Missing answers
// true for a value below 0.
const noValue = -1

// ExtractSoak turns the CSV of the soak run into the slope of each series and
// the error rate of the CLI runs. soak.Assess computes them, so the nightly
// figures are the figures of the growth rule.
func ExtractSoak(r io.Reader) ([]Measurement, error) {
	samples, err := readSamples(r)
	if err != nil {
		return nil, err
	}

	if len(samples) < soak.MinSamples {
		return nil, fmt.Errorf("%d samples, want at least %d: %w", len(samples), soak.MinSamples, ErrTooFewSamples)
	}

	assessed, err := soak.Assess("postgres", samples)
	if err != nil {
		return nil, fmt.Errorf("assess soak samples: %w", err)
	}

	// With no CLI run the error rate reads as 0, which no budget would refuse.
	if assessed.TotalRuns == 0 {
		return nil, fmt.Errorf("the soak run ended no CLI run: %w", ErrNoMeasurement)
	}

	if err := errors.Join(checkGauges(samples), checkEnd(samples)); err != nil {
		return nil, err
	}

	return append(slopes(assessed), soakFigure("soak.error-rate", unitRatio, assessed.ErrorRate)), nil
}

// maxMissing is the largest part of the samples of the growth rule that may
// have no goroutines or no heap. One read of the metrics can fail on a busy
// machine, but a slope over a few points is no measurement.
const maxMissing = 0.05

// checkGauges refuses a run that lost the goroutines or the heap. The server
// always exports both. soak.Assess leaves out a sample without a value and
// needs only two others. The file descriptors are readable on Linux only.
func checkGauges(samples []soak.Sample) error {
	// The growth rule leaves out the first third of the run.
	window := samples[len(samples)/3:]
	missing := 0

	for i, sample := range window {
		if sample.Goroutines >= 0 && sample.HeapBytes >= 0 {
			continue
		}

		if i >= len(window)-soak.MinSamples {
			return fmt.Errorf("the last %d soak samples lack goroutines or heap: %w", soak.MinSamples, ErrMissingField)
		}

		missing++
	}

	if float64(missing) > maxMissing*float64(len(window)) {
		return fmt.Errorf("%d of %d soak samples lack goroutines or heap: %w", missing, len(window), ErrMissingField)
	}

	return nil
}

// checkEnd refuses a run whose last samples have no CLI run that passed. The
// server or the workers stopped, and the slopes of an idle server look good.
func checkEnd(samples []soak.Sample) error {
	passed := 0
	for _, sample := range samples[len(samples)-soak.MinSamples:] {
		passed += sample.Runs - sample.Failures
	}

	if passed <= 0 {
		return fmt.Errorf("no CLI run passed in the last %d soak samples: %w", soak.MinSamples, ErrIncomplete)
	}

	return nil
}

// slopes answers the slope of each series that has data.
func slopes(assessed soak.Assessment) []Measurement {
	var ms []Measurement

	for _, verdict := range assessed.Metrics {
		var name, unit string

		switch verdict.Name {
		case soak.MetricGoroutines:
			name, unit = "soak.goroutines.slope", unitPerMinute
		case soak.MetricHeapBytes:
			name, unit = "soak.heap.slope", unitBytesPerMinute
		case soak.MetricFDs:
			name, unit = "soak.fds.slope", unitPerMinute
		default:
			continue
		}

		if !verdict.Skipped {
			ms = append(ms, soakFigure(name, unit, verdict.SlopePerMinute))
		}
	}

	return ms
}

func soakFigure(name, unit string, v float64) Measurement {
	return Measurement{Name: name, Unit: unit, Scope: scopeSoak, P50: nil, P95: nil, Max: &v}
}

// readSamples reads the CSV that soak.WriteCSV writes. The header must be the
// same, so that a changed column order is an error and not a wrong figure.
func readSamples(r io.Reader) ([]soak.Sample, error) {
	data, err := readInput(r)
	if err != nil {
		return nil, fmt.Errorf("soak csv: %w", err)
	}

	// The reader refuses a row with another number of fields than the header.
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadCSV, err)
	}

	header := []string{
		"elapsed_s", "goroutines", "heap_bytes", "fds", "db_conns", "runs", "failures", "error_rate",
	}
	if len(rows) == 0 || !slices.Equal(rows[0], header) {
		return nil, fmt.Errorf("want the header %q: %w", header, ErrBadCSV)
	}

	samples := make([]soak.Sample, 0, len(rows))

	for i, row := range rows[1:] {
		// Go evaluates the calls in the order of the fields, which is the order
		// of the columns.
		p := &rowParser{header: header, row: row, next: 0, err: nil}
		samples = append(samples, soak.Sample{
			ElapsedSeconds: p.required(),
			Goroutines:     p.gauge(),
			HeapBytes:      p.gauge(),
			FDs:            p.gauge(),
			DBConns:        p.gauge(),
			Runs:           p.count(),
			Failures:       p.count(),
			ErrorRate:      p.required(),
		})

		if p.err != nil {
			return nil, fmt.Errorf("soak csv: sample %d: %w", i+1, p.err)
		}
	}

	return samples, checkOrder(samples)
}

// checkOrder refuses samples whose time does not increase: a slope over them is
// 0 or wrong. The last sample may have the time of the one before it, because
// the run can end just after a sample and the CSV rounds to 0.1 seconds.
func checkOrder(samples []soak.Sample) error {
	for i := 1; i < len(samples); i++ {
		before, now := samples[i-1].ElapsedSeconds, samples[i].ElapsedSeconds
		if now < before || now == before && i < len(samples)-1 {
			return fmt.Errorf("sample %d: elapsed_s does not increase: %w", i+1, ErrBadCSV)
		}
	}

	return nil
}

// rowParser reads the fields of one row from left to right and keeps the first
// error.
type rowParser struct {
	header, row []string
	next        int
	err         error
}

// field answers the column index of the next field and its text.
func (p *rowParser) field() (int, string) {
	col := p.next
	p.next++

	return col, p.row[col]
}

func (p *rowParser) fail(col int, err error) {
	if p.err == nil {
		p.err = fmt.Errorf("%s holds %q: %w", p.header[col], p.row[col], err)
	}
}

// required reads a figure that each row has.
func (p *rowParser) required() float64 {
	return p.figure(p.field())
}

// gauge reads a figure that is empty when the run could not read it.
func (p *rowParser) gauge() float64 {
	col, text := p.field()
	if text == "" {
		return noValue
	}

	return p.figure(col, text)
}

func (p *rowParser) figure(col int, text string) float64 {
	const bits = 64

	v, err := strconv.ParseFloat(text, bits)
	switch {
	case err != nil:
		p.fail(col, ErrBadCSV)
	case !validFigure(v, 0):
		p.fail(col, ErrInvalidFigure)
	default:
	}

	return v
}

// count reads a number of CLI runs.
func (p *rowParser) count() int {
	col, text := p.field()

	n, err := strconv.Atoi(text)
	switch {
	case err != nil:
		p.fail(col, ErrBadCSV)
	case n < 0:
		p.fail(col, ErrInvalidFigure)
	default:
	}

	return n
}
