package localapi

import "context"

// Presets (contracts §32.2): what to back up and how long to keep it, in
// a word instead of paths and numbers.

// The "what to back up" presets.
const (
	PresetPhotos    = "photos"
	PresetDocuments = "documents"
	PresetHome      = "home"
	PresetDocker    = "docker"
)

// PresetNames are the presets of what to back up, in the order shown.
var PresetNames = []string{PresetPhotos, PresetDocuments, PresetHome, PresetDocker}

// The "how long to keep" presets.
const (
	KeepStandard = "standard"
	KeepLean     = "lean"
	KeepCustom   = "custom"
)

// KeepPreset is a named retention.
type KeepPreset struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Text      string       `json:"text"` // the numbers in words
	Retention SetRetention `json:"retention"`
}

// KeepPresets are the named retentions. Standard is the default retention
// of a new set (state.DefaultRetention; a daemon test checks they agree).
var KeepPresets = []KeepPreset{
	{ID: KeepStandard, Name: "Standard", Text: "7 daily, 4 weekly, 12 monthly and 3 yearly snapshots",
		Retention: SetRetention{KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 12, KeepYearly: 3}},
	{ID: KeepLean, Name: "Lean", Text: "7 daily, 4 weekly and 3 monthly snapshots (less space, three months back)",
		Retention: SetRetention{KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 3, KeepYearly: 0}},
}

// KeepPresetRetention returns the retention of a keep preset id.
func KeepPresetRetention(id string) (SetRetention, bool) {
	for _, k := range KeepPresets {
		if k.ID == id {
			return k.Retention, true
		}
	}
	return SetRetention{}, false
}

// KeepPresetOf names the preset a retention is, or KeepCustom.
func KeepPresetOf(r SetRetention) string {
	for _, k := range KeepPresets {
		if k.Retention == r {
			return k.ID
		}
	}
	return KeepCustom
}

// FolderPreset is one "what to back up" preset as resolved on this
// computer: the folders of its kind that exist here (none: Sources is
// empty) and the patterns it leaves out (restic --exclude).
type FolderPreset struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Sources  []string `json:"sources"`  // never null
	Excludes []string `json:"excludes"` // never null
	Note     string   `json:"note,omitempty"`
}

// PresetList is the answer of GET /v1/presets.
type PresetList struct {
	What []FolderPreset `json:"what"` // never null; every name of PresetNames, in order
	Keep []KeepPreset   `json:"keep"` // never null
}

// Preset returns the "what" preset id of l.
func (l PresetList) Preset(id string) (FolderPreset, bool) {
	for _, p := range l.What {
		if p.ID == id {
			return p, true
		}
	}
	return FolderPreset{}, false
}

// Presets calls GET /v1/presets.
func (c *Client) Presets(ctx context.Context) (PresetList, error) {
	var out PresetList
	err := c.do(ctx, "GET", "/v1/presets", nil, &out)
	return out, err
}
