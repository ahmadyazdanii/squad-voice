package engine

import (
	"context"
	"path/filepath"
	"time"

	"squadvoice/internal/config"
	"squadvoice/internal/nat"
	"squadvoice/internal/server"
)

// portmapFile is the record of the mappings we asked the router for.
const portmapFile = "portmap.json"

// mapConfig is the port mapping setup of this engine: the record lives in
// the data folder.
func (e *Engine) mapConfig() nat.MapConfig {
	var c nat.MapConfig
	if e.opt.DataDir != "" {
		c.StorePath = filepath.Join(e.opt.DataDir, portmapFile)
	}
	return c
}

// permOf turns the stored setting into the permission the server works with.
// Not asked is treated as off, so nothing waits for an answer.
func permOf(v string) server.PortMapPerm {
	switch v {
	case config.PortMappingOn:
		return server.PermOn
	case config.PortMappingOff:
		return server.PermOff
	}
	return server.PermNotAsked
}

// SetPortMapping records the answer to "may SquadVoice ask your router to open
// a port?": config.PortMappingOn or config.PortMappingOff. It takes effect at
// once, also while hosting, and never interrupts the room. Turning it off
// removes our mapping (and one an earlier run left behind), in the background.
func (e *Engine) SetPortMapping(v string) {
	if v != config.PortMappingOn {
		v = config.PortMappingOff
	}
	e.cfg.Update(func(s *config.Settings) { s.PortMapping = v })
	e.mu.Lock()
	srv := e.srv
	e.mu.Unlock()
	if srv != nil {
		srv.SetPortMapping(permOf(v))
		return
	}
	if v == config.PortMappingOff {
		cfg := e.mapConfig()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			nat.CleanStale(ctx, cfg) // sends nothing when nothing is recorded
		}()
	}
}

// SetRandomPort switches "use a random port" on or off (see config.Store).
// The new port is used the next time a room is hosted.
func (e *Engine) SetRandomPort(on bool) { e.cfg.SetRandomPort(on) }

// SetHostOn remembers where the user last chose to host: config.HostOnPC or
// the ID of a saved relay.
func (e *Engine) SetHostOn(v string) { e.cfg.Update(func(s *config.Settings) { s.HostOn = v }) }
