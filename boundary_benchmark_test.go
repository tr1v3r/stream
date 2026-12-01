package stream_test

import (
	"math/bits"
	"testing"

	"github.com/tr1v3r/stream"
)

func BenchmarkConsumerPace(b *testing.B) {
	const size = 32 * 1024
	values := makeUnsorted(size)
	for _, tc := range []struct {
		name    string
		order   bool
		workers int
	}{
		{"serial", false, 0},
		{"parallel", false, 4},
		{orderedMode, true, 4},
	} {
		for _, pace := range []struct {
			name   string
			rounds int
		}{
			{"fast", 0},
			{"slow", 64},
		} {
			b.Run(tc.name+"/"+pace.name, func(b *testing.B) {
				for b.Loop() {
					p := stream.Of(values...)
					if tc.workers != 0 {
						p = p.Parallel(tc.workers)
					}
					if tc.order {
						p = p.Ordered()
					}
					sum := uint64(0)
					for v := range p.Map(func(i int) int { return i + 1 }).Seq() {
						n := uint64(v)
						for range pace.rounds {
							n = bits.RotateLeft64(n*0x9e3779b97f4a7c15, 17)
						}
						sum += n
					}
					if sum == 0 {
						b.Fatal("unexpected zero checksum")
					}
				}
				b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*size), "ns/elem")
			})
		}
	}
}
