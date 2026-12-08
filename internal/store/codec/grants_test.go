package codec_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
)

func TestExpiryToMsNil(t *testing.T) {
	t.Parallel()

	_, ok, err := codec.ExpiryToMs(nil)
	if err != nil {
		t.Fatalf("ExpiryToMs(nil): %v", err)
	}
	if ok {
		t.Fatal("ExpiryToMs(nil) has a value, want none")
	}
	got, ok, err := codec.ExpiryFromMs(nil)
	if err != nil {
		t.Fatalf("ExpiryFromMs(nil): %v", err)
	}
	if ok {
		t.Fatalf("ExpiryFromMs(nil) = %v, want none", got)
	}
}

func TestExpiryRoundTripUTC(t *testing.T) {
	t.Parallel()

	in := time.Date(2026, 10, 13, 21, 5, 0, 123000000, time.FixedZone("X", 2*3600))
	ms, ok, err := codec.ExpiryToMs(&in)
	if err != nil {
		t.Fatalf("ExpiryToMs: %v", err)
	}
	if !ok {
		t.Fatal("ExpiryToMs has no value")
	}
	wantMs := in.UTC().Truncate(time.Millisecond).UnixMilli()
	if ms != wantMs {
		t.Fatalf("ms = %d, want %d", ms, wantMs)
	}
	got, ok, err := codec.ExpiryFromMs(&ms)
	if err != nil {
		t.Fatalf("ExpiryFromMs: %v", err)
	}
	if !ok || !got.Equal(in.UTC().Truncate(time.Millisecond)) || got.Location() != time.UTC {
		t.Fatalf("got = %v loc=%v, want UTC %v", got, got.Location(), in.UTC().Truncate(time.Millisecond))
	}
}

func TestExpiryFromMsNegative(t *testing.T) {
	t.Parallel()

	ms := int64(-1)
	if _, _, err := codec.ExpiryFromMs(&ms); err == nil {
		t.Fatal("ExpiryFromMs(-1) error = nil, want error")
	}
}

func TestExpiryToMsNegative(t *testing.T) {
	t.Parallel()

	before := time.UnixMilli(-1).UTC()
	if _, ok, err := codec.ExpiryToMs(&before); err == nil || ok {
		t.Fatalf("ExpiryToMs(1 ms before the epoch) = (%v, %v), want an error", ok, err)
	}

	epoch := time.UnixMilli(0).UTC()

	ms, ok, err := codec.ExpiryToMs(&epoch)
	if err != nil || !ok || ms != 0 {
		t.Fatalf("ExpiryToMs(epoch) = (%d, %v, %v), want (0, true, nil)", ms, ok, err)
	}

	negative := int64(-1)
	if _, ok, err := codec.ExpiryFromMs(&negative); err == nil || ok {
		t.Fatalf("ExpiryFromMs(-1) = (%v, %v), want an error", ok, err)
	}
}
