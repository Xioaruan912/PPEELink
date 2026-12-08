package xraycore

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const accountTrafficSpoolFile = "account-traffic.pending.json"
const accountTrafficSpoolMaxBytes = 16 << 20

// Only the current batch can have been submitted. Later counters are persisted
// separately and may be merged until promoted to the next immutable batch.
type accountTrafficState struct {
	StreamID string               `json:"streamId"`
	Sequence int64                `json:"sequence"`
	Current  *AccountTrafficBatch `json:"current,omitempty"`
	Staged   map[string]Counter   `json:"staged,omitempty"`
}

type accountTrafficOutbox struct {
	state accountTrafficState
	dir   string
	dirty bool
}

func openAccountTrafficOutbox(dir string) (*accountTrafficOutbox, error) {
	o := &accountTrafficOutbox{dir: dir}
	path := filepath.Join(dir, accountTrafficSpoolFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	if !info.Mode().IsRegular() || info.Size() > accountTrafficSpoolMaxBytes {
		return o, fmt.Errorf("invalid account traffic spool file")
	}
	f, err := os.Open(path)
	if err != nil {
		return o, err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return o, fmt.Errorf("account traffic spool changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(f, accountTrafficSpoolMaxBytes+1))
	if err != nil {
		return o, err
	}
	if len(raw) > accountTrafficSpoolMaxBytes {
		return o, fmt.Errorf("account traffic spool exceeds its size limit")
	}
	var state accountTrafficState
	if err := json.Unmarshal(raw, &state); err != nil {
		return o, err
	}
	id, err := hex.DecodeString(state.StreamID)
	if err != nil || len(id) != 16 || state.StreamID != hex.EncodeToString(id) || state.Sequence < 1 ||
		(state.Current != nil && (state.Current.StreamID != state.StreamID || state.Current.Sequence != state.Sequence || len(state.Current.Counters) == 0)) {
		return o, fmt.Errorf("invalid account traffic spool state")
	}
	o.state = state
	return o, nil
}

func (o *accountTrafficOutbox) active() bool { return o.state.StreamID != "" }

func (o *accountTrafficOutbox) enable() error {
	if !o.active() {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return err
		}
		o.state.StreamID, o.state.Sequence = hex.EncodeToString(id[:]), 1
		o.dirty = true
	}
	return o.save()
}

func (o *accountTrafficOutbox) collect(deltas map[string]Counter) {
	for email, c := range deltas {
		if !strings.HasPrefix(email, "u") || c.Up < 0 || c.Down < 0 || c == (Counter{}) {
			continue
		}
		if id, err := strconv.Atoi(email[1:]); err != nil || id <= 0 {
			continue
		}
		if o.state.Staged == nil {
			o.state.Staged = map[string]Counter{}
		}
		pending := o.state.Staged[email]
		o.state.Staged[email] = Counter{Up: pending.Up + c.Up, Down: pending.Down + c.Down}
		o.dirty = true
	}
}

func (o *accountTrafficOutbox) prepare(send bool) (*AccountTrafficBatch, error) {
	if send && o.state.Current == nil && len(o.state.Staged) != 0 {
		if o.state.Sequence == math.MaxInt64 {
			return nil, fmt.Errorf("account traffic spool sequence exhausted")
		}
		o.state.Current = &AccountTrafficBatch{o.state.StreamID, o.state.Sequence, o.state.Staged}
		o.state.Staged = nil
		o.dirty = true
	}
	if err := o.save(); err != nil {
		return nil, err
	}
	if !send {
		return nil, nil
	}
	return o.state.Current, nil
}

func (o *accountTrafficOutbox) acknowledge() error {
	current := o.state.Current
	if current == nil {
		return nil
	}
	o.state.Current = nil
	o.state.Sequence++
	o.dirty = true
	if err := o.save(); err != nil {
		// A crash can leave either state, but retrying the old one is safe.
		o.state.Current = current
		o.state.Sequence--
		return err
	}
	return nil
}

func (o *accountTrafficOutbox) hasPending() bool {
	return o.state.Current != nil || len(o.state.Staged) != 0
}

func (o *accountTrafficOutbox) save() error {
	if !o.dirty {
		return nil
	}
	raw, err := json.Marshal(o.state)
	if err != nil {
		return err
	}
	if len(raw) > accountTrafficSpoolMaxBytes {
		return fmt.Errorf("account traffic spool exceeds its size limit")
	}
	info, err := os.Lstat(o.dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid account traffic spool directory")
	}
	f, err := os.CreateTemp(o.dir, ".account-traffic-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(raw); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(o.dir, accountTrafficSpoolFile)); err != nil {
		return err
	}
	if err := syncWebsiteBatchDirectory(o.dir); err != nil {
		return err
	}
	o.dirty = false
	return nil
}
