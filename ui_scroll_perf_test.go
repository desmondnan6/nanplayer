package main

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/ui"
)

func BenchmarkAppScroll(b *testing.B) {
	for _, page := range []string{"live", "settings"} {
		b.Run(page, func(b *testing.B) {
			s := fakeShell()
			switch page {
			case "live":
				s.tab = tabLive
				for i := range 2000 {
					s.live.groups[0].Channels = append(s.live.groups[0].Channels, liveChannelRow{Name: fmt.Sprintf("频道 %d", i)})
				}
			case "settings":
				s.tab = tabSettings
			}
			tt := ui.NewTester(s.view, 390, 844)
			tt.SetInsets(54, 0, 34, 0)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				dy := float32(12)
				if i%2 == 1 {
					dy = -dy
				}
				tt.Scroll(ui.Point{X: 190, Y: 500}, 0, dy)
			}
		})
	}
}
