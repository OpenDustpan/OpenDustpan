## Decisions

- One function, `guarded`, runs each append of the recorder inside the back-off. The entry append, the installation append and the flush append all use it, so a new append path has to choose it.
- The recorder clock is injectable (`WithClock`), so tests move time and never sleep.
- The limiter stays as it is. The recorder gives the write back for a paused refusal, as it does for a failed one.
- No structure removes the need for the guard: the pause state is the guard, and a mutation test for each part takes the place of a structural check.

## Contract

```go
// WithClock sets the time source of the back-off. A nil clock keeps time.Now.
func (r *Recorder) WithClock(now func() time.Time) *Recorder
```

The constants `failuresBeforePause`, `basePause` and `maxPause` are unexported.
