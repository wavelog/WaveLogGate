package radio

import (
	"context"
	"fmt"
	"io"
	"math"
	"sync"
	"time"

	"waveloggate/internal/config"
	"waveloggate/internal/debug"
	"waveloggate/internal/wavelog"
)

// StatusCallback is called whenever radio status changes or needs reporting.
type StatusCallback func(status RigStatus, cfg *config.Profile)

// Poller polls a RadioClient every second and reports changes.
type Poller struct {
	mu          sync.Mutex
	client      RadioClient
	cfg         *config.Profile
	wlClient    *wavelog.Client
	onStatus    StatusCallback
	lastStatus  RigStatus
	lastUpdated time.Time
	cancel      context.CancelFunc
}

// NewPoller creates a Poller. onStatus is called whenever status changes (or 30 min force update).
func NewPoller(cfg *config.Profile, wlClient *wavelog.Client, onStatus StatusCallback) *Poller {
	return &Poller{
		cfg:      cfg,
		wlClient: wlClient,
		onStatus: onStatus,
	}
}

// UpdateConfig updates the profile and radio client.
func (p *Poller) UpdateConfig(cfg *config.Profile) {
	p.mu.Lock()
	old := p.client
	p.cfg = cfg
	p.client = buildClient(cfg)
	p.mu.Unlock()

	// Outside the lock: closing waits for the command in progress.
	closeClient(old)
}

// Start begins polling in a background goroutine.
func (p *Poller) Start(ctx context.Context) {
	p.mu.Lock()
	p.client = buildClient(p.cfg)
	p.mu.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	p.cancel = cancel

	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		for {
			p.poll()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// Stop stops the poller and closes the radio connection.
func (p *Poller) Stop() {
	if p.cancel != nil {
		p.cancel()
	}
	p.mu.Lock()
	client := p.client
	p.mu.Unlock()
	closeClient(client)
}

// closeClient releases a client that holds a connection open (hamlib).
func closeClient(client RadioClient) {
	if c, ok := client.(io.Closer); ok {
		_ = c.Close()
	}
}

// SetFreqMode issues a QSY command through the current radio client.
func (p *Poller) SetFreqMode(hz int64, mode string) error {
	p.mu.Lock()
	client := p.client
	cfg := p.cfg
	p.mu.Unlock()

	if client == nil {
		return fmt.Errorf("no radio client configured")
	}

	// Reverse satellite offset: the incoming frequency is the displayed
	// (offset-corrected) value. Subtract the offset so the radio receives
	// the IF frequency.
	if cfg.SatEnabled && cfg.SatRxOffsetMHz != 0 {
		hz = ReverseSatOffset(hz, cfg.SatRxOffsetMHz)
		debug.Log("[QSY] sat reverse RX offset → %d Hz", hz)
	}

	modes, _ := client.GetModes()
	debug.Log("[QSY] requested mode=%q freq=%d available=%v", mode, hz, modes)

	targetMode := SelectMode(mode, hz, modes)
	debug.Log("[QSY] resolved targetMode=%q WavelogPmode=%v", targetMode, cfg.WavelogPmode)

	setMode := ""
	if cfg.WavelogPmode && targetMode != "" {
		setMode = targetMode
	}

	debug.Log("[QSY] sending to radio: freq=%d mode=%q", hz, setMode)
	return client.SetFreqMode(hz, setMode)
}

// SetTxFreq sets the TX (VFO B) frequency in split mode.
func (p *Poller) SetTxFreq(hz int64) error {
	p.mu.Lock()
	client := p.client
	cfg := p.cfg
	p.mu.Unlock()

	if client == nil {
		return fmt.Errorf("no radio client configured")
	}

	// Reverse satellite offset for TX frequency.
	if cfg.SatEnabled && cfg.SatTxOffsetMHz != 0 {
		hz = ReverseSatOffset(hz, cfg.SatTxOffsetMHz)
		debug.Log("[QSY] sat reverse TX offset → %d Hz", hz)
	}

	return client.SetTxFreq(hz)
}

func (p *Poller) poll() {
	p.mu.Lock()
	client := p.client
	cfg := p.cfg
	p.mu.Unlock()

	if client == nil {
		return
	}

	status, err := client.GetStatus()
	if err != nil {
		return
	}

	// Optionally zero out power. HamlibClient already skips the RFPOWER read
	// when this is set; this is the backstop that also covers FLRig, which
	// reports power unconditionally.
	if cfg.IgnorePwr {
		status.Power = 0
	}

	// Check for unsupported float power values
	if math.IsNaN(status.Power) || math.IsInf(status.Power, 0) {
		status.Power = 0
	}

	// Apply satellite/transverter frequency offsets.
	ApplySatOffsets(&status, cfg)

	p.mu.Lock()
	changed := !statusEqual(status, p.lastStatus)
	forceUpdate := time.Since(p.lastUpdated) > 30*time.Minute
	if changed || forceUpdate {
		p.lastStatus = status
		p.lastUpdated = time.Now()
		p.mu.Unlock()

		if p.onStatus != nil {
			p.onStatus(status, cfg)
		}

		// Send to Wavelog.
		if p.wlClient != nil {
			data := wavelog.RadioData{
				Frequency: int64(math.Round(status.FreqA)),
				Mode:      status.Mode,
				Power:     status.Power,
				Split:     status.Split,
			}
			if status.Split {
				data.FrequencyRx = int64(math.Round(status.FreqB))
				data.ModeRx = status.ModeB
			}
			if cfg.SatEnabled {
				data.PropMode = "SAT"
				data.SatName = cfg.SatName
				data.SatMode = cfg.SatMode
			}
			_ = p.wlClient.UpdateRadioStatus(data)
		}
	} else {
		p.mu.Unlock()
	}
}

func statusEqual(a, b RigStatus) bool {
	return a.FreqA == b.FreqA &&
		a.FreqB == b.FreqB &&
		a.Mode == b.Mode &&
		a.ModeB == b.ModeB &&
		a.Power == b.Power &&
		a.Split == b.Split
}

func buildClient(cfg *config.Profile) RadioClient {
	if cfg == nil {
		return nil
	}
	switch {
	case cfg.FlrigEna:
		return NewFLRig(cfg.FlrigHost, cfg.FlrigPort)
	case cfg.HamlibEna:
		// Connect to rigctld via TCP for both internal (managed) and external modes
		// Internal mode: hamlib manager starts rigctld, poller connects to it
		// External mode: user runs rigctld manually, poller connects to it
		return NewHamlib(cfg.HamlibHost, cfg.HamlibPort, !cfg.IgnorePwr, cfg.HamlibMaxPower)
	default:
		return nil
	}
}
