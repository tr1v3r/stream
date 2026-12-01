package stream_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/tr1v3r/stream"
)

const (
	orderedMode   = "ordered"
	unorderedMode = "unordered"
)

func TestTerminalCancellationAfterSectionBoundary(t *testing.T) {
	for _, ordered := range []bool{false, true} {
		name := unorderedMode
		if ordered {
			name = orderedMode
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			wantErr := errors.New("filter callback failed")
			// Keep the source finite so a regression fails without hanging.
			const size = 10000
			var pulls atomic.Int64
			s := stream.From(func(yield func(int) bool) {
				for i := range size {
					pulls.Add(1)
					if !yield(i) {
						return
					}
				}
			}, -1).Parallel(2)
			if ordered {
				s = s.Ordered()
			}
			p := stream.Wrap(s).Filter(func(v int) bool {
				if v == 0 {
					cancel(wantErr)
				}
				return false
			}).Skip(0).WithContext(ctx)

			if got := p.ToSlice(); len(got) != 0 {
				t.Fatalf("filtered results = %v, want empty", got)
			}
			if got := context.Cause(ctx); !errors.Is(got, wantErr) {
				t.Fatalf("cancellation cause = %v, want %v", got, wantErr)
			}
			if got := pulls.Load(); got >= size {
				t.Fatalf("source was exhausted despite cancellation: %d pulls", got)
			}
		})
	}
}

func TestConcatStopsPullingCancelledChild(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var pulls int
	child := stream.From(func(yield func(int) bool) {
		for i := range 100 {
			pulls++
			if !yield(i) {
				return
			}
		}
	}, -1).Filter(func(int) bool {
		cancel()
		return false
	}).WithContext(ctx)

	got := stream.Concat(child, stream.SliceOf(99)).ToSlice()
	if !slices.Equal(got, []int{99}) {
		t.Fatalf("Concat result = %v, want [99]", got)
	}
	if pulls > 2 {
		t.Fatalf("cancelled child pulled %d elements, want at most 2", pulls)
	}
}

func TestParallelBackpressureWithSlowConsumer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		maxPulls int
	}{
		// With 2 workers: input and output queues, workers, feeder, and consumer.
		{unorderedMode, 8 * 64},
		// Two ordered batches may be in flight until fully delivered.
		{orderedMode, 2 * 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const size = 1025
				var pulls int
				started := make(chan struct{})
				release := make(chan struct{})
				done := make(chan []int, 1)

				s := stream.From(func(yield func(int) bool) {
					for i := range size {
						pulls++
						if !yield(i) {
							return
						}
					}
				}, size).Parallel(2)
				if tc.name == orderedMode {
					s = s.Ordered()
				}
				p := stream.Wrap(s).Map(func(i int) int { return i + 1 })
				go func() {
					var got []int
					for v := range p.Seq() {
						if len(got) == 0 {
							close(started)
							<-release
						}
						got = append(got, v)
					}
					done <- got
				}()

				<-started
				synctest.Wait()
				if pulls > tc.maxPulls {
					t.Errorf("source pulled %d elements while consumer stalled, want at most %d", pulls, tc.maxPulls)
				}
				close(release)
				got := <-done
				if tc.name == unorderedMode {
					slices.Sort(got)
				}
				if len(got) != size {
					t.Fatalf("received %d elements, want %d", len(got), size)
				}
				for i, v := range got {
					if v != i+1 {
						t.Fatalf("result[%d] = %d, want %d", i, v, i+1)
					}
				}
			})
		})
	}
}

func TestMatchTerminalsOnCancelledStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if stream.Of(1).WithContext(ctx).AllMatch(func(int) bool { return true }) {
		t.Error("cancelled AllMatch reported a match")
	}
	if stream.Of(1).WithContext(ctx).NonMatch(func(int) bool { return false }) {
		t.Error("cancelled NonMatch reported a match")
	}
}

func TestPickStopsAtLastSelectedIndex(t *testing.T) {
	for _, tc := range []struct {
		name             string
		start, end, step int
		want             []int
		pulls            int
	}{
		{"single", 0, 0, 1, []int{0}, 1},
		{"unaligned end", 1, 6, 3, []int{1, 4}, 5},
		{"empty range", 4, 2, 1, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pulls := 0
			s := stream.From(func(yield func(int) bool) {
				for i := range 10 {
					pulls++
					if !yield(i) {
						return
					}
				}
			}, -1)
			got := s.Pick(tc.start, tc.end, tc.step).ToSlice()
			if !slices.Equal(got, tc.want) || pulls != tc.pulls {
				t.Fatalf("got %v after %d pulls, want %v after %d", got, pulls, tc.want, tc.pulls)
			}
		})
	}
}

func TestCancelWhileConsumerIsStalled(t *testing.T) {
	for _, mode := range []string{orderedMode, unorderedMode} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				sourceDone := make(chan struct{})
				s := stream.From(func(yield func(int) bool) {
					defer close(sourceDone)
					for i := 0; yield(i); i++ {
					}
				}, -1).WithContext(ctx).Parallel(2)
				if mode == orderedMode {
					s = s.Ordered()
				}
				first := make(chan struct{})
				done := make(chan int, 1)
				go func() {
					delivered := 0
					for range s.Map(func(v int) int { return v }).Seq() {
						delivered++
						if delivered == 1 {
							close(first)
							<-ctx.Done()
						}
					}
					done <- delivered
				}()
				<-first
				synctest.Wait() // The consumer is paused and upstream has filled its window.
				cancel()
				if got := <-done; got != 1 {
					t.Errorf("delivered %d elements, want 1", got)
				}
				select {
				case <-sourceDone:
				default:
					t.Error("terminal returned before the source exited")
				}
			})
		})
	}
}
