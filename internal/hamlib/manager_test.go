package hamlib

import (
	"slices"
	"testing"

	"waveloggate/internal/config"
)

func TestBuildArgsSerialSettings(t *testing.T) {
	base := []string{"-m", "3088", "-r", "COM19", "-s", "19200", "-t", "4532"}
	tests := []struct {
		name     string
		parity   string
		stopBits int
		want     []string
	}{
		{"not set", "", 0, nil},
		{"none and default stop bits", "none", 0, nil},
		{"odd parity", "odd", 0, []string{"--set-conf=serial_parity=Odd"}},
		{"even parity, two stop bits", "even", 2, []string{"--set-conf=serial_parity=Even", "--set-conf=stop_bits=2"}},
		{"one stop bit", "none", 1, []string{"--set-conf=stop_bits=1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildArgs(config.Profile{
				HamlibModel:    3088,
				HamlibDevice:   "COM19",
				HamlibBaud:     19200,
				HamlibPort:     "4532",
				HamlibParity:   tt.parity,
				HamlibStopBits: tt.stopBits,
			})
			if want := slices.Concat(base, tt.want); !slices.Equal(got, want) {
				t.Errorf("buildArgs() = %q, want %q", got, want)
			}
		})
	}
}
