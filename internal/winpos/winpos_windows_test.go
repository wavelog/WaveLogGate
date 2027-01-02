package winpos

import "testing"

func TestClamp(t *testing.T) {
	area := rect{0, 0, 1920, 1040}
	tests := []struct {
		name     string
		in, want rect
	}{
		{"inside is unchanged", rect{100, 100, 700, 900}, rect{100, 100, 700, 900}},
		{"unplugged monitor on the right", rect{2500, 200, 3100, 900}, rect{1320, 200, 1920, 900}},
		{"unplugged monitor on the left", rect{-1500, 200, -900, 900}, rect{0, 200, 600, 900}},
		{"unplugged monitor above", rect{100, -1000, 700, -300}, rect{100, 0, 700, 700}},
		{"unplugged monitor below", rect{100, 1500, 700, 2200}, rect{100, 340, 700, 1040}},
		{"only a sliver visible", rect{1910, 200, 2510, 900}, rect{1320, 200, 1920, 900}},
		{"title bar above the screen", rect{100, -400, 700, 300}, rect{100, 0, 700, 700}},
		{"larger than the work area", rect{100, 100, 4000, 3000}, rect{0, 0, 1920, 1040}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := clamp(tt.in, area); got != tt.want {
				t.Errorf("clamp(%v) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestPlacementArea(t *testing.T) {
	tests := []struct {
		name string
		mi   monitorInfo
		want rect
	}{
		{
			"taskbar at the bottom",
			monitorInfo{Monitor: rect{0, 0, 1920, 1080}, Work: rect{0, 0, 1920, 1040}},
			rect{-8, 0, 1928, 1048},
		},
		{
			"taskbar at the top",
			monitorInfo{Monitor: rect{0, 0, 1920, 1080}, Work: rect{0, 40, 1920, 1080}},
			rect{-8, 0, 1928, 1048},
		},
		{
			"secondary monitor left of the primary",
			monitorInfo{Monitor: rect{-2560, -200, 0, 1240}, Work: rect{-2560, -200, 0, 1200}},
			rect{-2568, -200, 8, 1208},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := placementArea(tt.mi, 8); got != tt.want {
				t.Errorf("placementArea() = %v, want %v", got, tt.want)
			}
		})
	}
}
