package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Summary is what a data directory holds, for messages (contracts
// §28.1.2). Peek reads it without the lock, without migrating and
// without validating: it decodes only the keys it needs and ignores the
// rest (no DisallowUnknownFields). Counts only: no name of a friend, set,
// device or path.
type Summary struct {
	Role              string // "box" or "device" ("" read as box)
	Friends           int    // pairings
	PendingInvites    int
	BoxSets           int // sets with source "box" (or none)
	DeviceSets        int // sets with source "device"
	Devices           int // enrolled devices
	PendingEnrolments int
	HouseholdKey      bool
	BoxName           string // a device's link: the box's name ("" when none)
	LinkState         string // a device's link state ("" when none)
}

// peekFile is the part of state.json that Peek reads.
type peekFile struct {
	Role           string            `json:"role"`
	Pairings       []json.RawMessage `json:"pairings"`
	PendingInvites []json.RawMessage `json:"pending_invites"`
	Sets           []struct {
		Source string `json:"source"`
	} `json:"sets"`
	Devices           []json.RawMessage `json:"devices"`
	PendingEnrolments []json.RawMessage `json:"pending_enrolments"`
	Recovery          struct {
		HouseholdKey string `json:"household_key"`
	} `json:"recovery"`
	DeviceLink *struct {
		State   string `json:"state"`
		BoxName string `json:"box_name"`
	} `json:"device_link"`
}

// Peek reads DIR/state.json. It returns an error satisfying
// errors.Is(err, fs.ErrNotExist) when there is no file.
func Peek(dataDir string) (Summary, error) {
	data, err := os.ReadFile(filepath.Join(dataDir, FileName))
	if err != nil {
		return Summary{}, err
	}
	var f peekFile
	if err := json.Unmarshal(data, &f); err != nil {
		return Summary{}, fmt.Errorf("state: %s is not readable: %w", FileName, err)
	}
	s := Summary{
		Role:              f.Role,
		Friends:           len(f.Pairings),
		PendingInvites:    len(f.PendingInvites),
		Devices:           len(f.Devices),
		PendingEnrolments: len(f.PendingEnrolments),
		HouseholdKey:      f.Recovery.HouseholdKey != "",
	}
	if s.Role == "" {
		s.Role = RoleBox
	}
	for _, set := range f.Sets {
		if set.Source == SetSourceDevice {
			s.DeviceSets++
		} else {
			s.BoxSets++
		}
	}
	if f.DeviceLink != nil {
		s.BoxName, s.LinkState = f.DeviceLink.BoxName, f.DeviceLink.State
	}
	return s, nil
}

// FromState is the same summary of a loaded state.
func (Summary) FromState(st *State) Summary {
	s := Summary{
		Role:              st.Role,
		Friends:           len(st.Pairings),
		PendingInvites:    len(st.PendingInvites),
		Devices:           len(st.Devices),
		PendingEnrolments: len(st.PendingEnrolments),
		HouseholdKey:      st.Recovery.HouseholdKey != "",
	}
	if s.Role == "" {
		s.Role = RoleBox
	}
	for _, set := range st.Sets {
		if set.Source == SetSourceDevice {
			s.DeviceSets++
		} else {
			s.BoxSets++
		}
	}
	if st.DeviceLink != nil {
		s.BoxName, s.LinkState = st.DeviceLink.BoxName, st.DeviceLink.State
	}
	return s
}

// Holds is the box's content in words, the non-zero parts only: "2
// friends", "1 pending invite", "3 backup sets", "1 laptop's backups",
// "2 laptops", "1 laptop being added", "the household key". The parts
// are joined with ", " and a last " and ". It returns "nothing" when
// every part is zero.
func (s Summary) Holds() string {
	var parts []string
	add := func(n int, one, many string) {
		switch {
		case n == 1:
			parts = append(parts, "1 "+one)
		case n > 1:
			parts = append(parts, fmt.Sprintf("%d %s", n, many))
		}
	}
	add(s.Friends, "friend", "friends")
	add(s.PendingInvites, "pending invite", "pending invites")
	add(s.BoxSets, "backup set", "backup sets")
	add(s.DeviceSets, "laptop's backups", "laptops' backups")
	add(s.Devices, "laptop", "laptops")
	add(s.PendingEnrolments, "laptop being added", "laptops being added")
	if s.HouseholdKey {
		parts = append(parts, "the household key")
	}
	switch len(parts) {
	case 0:
		return "nothing"
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}
