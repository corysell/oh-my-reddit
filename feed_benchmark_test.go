package main

import (
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// Run with go test -run '^$' -bench BenchmarkFeed -benchtime=60x -benchmem
// At two comments a second these snapshots span about 8 to 167 minutes.
// Exercise the actual viewport and status bar, without network or terminal I/O.
func BenchmarkFeed(b *testing.B) {
	previous := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(previous)
	for _, n := range []int{1000, 5000, 10000, 20000} {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			m := feedTestModel()
			m.startFeed("/comments/test", "Live match", "r/soccer", true)
			m.ready = false // populate without redrawing the entire history for each arrival
			base := liveHeap()
			now := time.Now()
			for i := 0; i < n; i++ {
				c := comment{
					id: fmt.Sprintf("t1_%d", i), author: fmt.Sprintf("fan_%d", i%500),
					body:  fmt.Sprintf("Comment %d: what a pass down the left. Can they keep up that pace through the second half?", i),
					score: i % 30, hasScore: true, postedAt: now.Add(-time.Duration(n-i) * 500 * time.Millisecond),
				}
				if i%4 == 3 {
					c.parentID = fmt.Sprintf("t1_%d", i-1)
				}
				m.enqueue([]comment{c})
				m.releaseOne()
				m.comments[i].shownAt = c.postedAt
			}
			m.ready = true
			m.refreshFeed()
			m.View()
			retained := liveHeap() - base
			frames := make([]time.Duration, b.N)
			b.ResetTimer()
			for i := range frames {
				// Keep four comments fading even during long benchmark runs.
				start := time.Now()
				for j := 0; j < 4; j++ {
					m.comments[n-1-j].shownAt = start.Add(-time.Duration(j) * 500 * time.Millisecond)
				}
				m.refreshFeed()
				m.View()
				frames[i] = time.Since(start)
			}
			b.StopTimer()
			slices.Sort(frames)
			b.ReportMetric(float64(retained)/(1<<20), "MiB-live")
			b.ReportMetric(float64(frames[(len(frames)-1)*95/100])/1e6, "ms/frame-p95")
			start := time.Now()
			for range 50 {
				next, _ := m.Update(tea.KeyMsg{Type: tea.KeyUp})
				m = next.(model)
				m.View()
			}
			b.ReportMetric(float64(time.Since(start))/50e6, "ms/up")
			runtime.KeepAlive(m)
		})
	}
}

func liveHeap() int64 {
	runtime.GC()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	return int64(mem.HeapAlloc)
}
