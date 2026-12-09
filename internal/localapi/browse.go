package localapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// The folder picker, folder sizes and disk space (contracts §32). Both
// roles answer; every path follows the set validation's rules, and bwf's
// data folder is never listed or counted.

// BrowseEntry is one folder of a listing.
type BrowseEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Link is the real path of a symbolic link to a folder: it cannot be
	// chosen (restic would save only the link); open Link instead.
	Link       string `json:"link,omitempty"`
	Selectable bool   `json:"selectable"`
	// HoldsData: bwf's data folder is inside (the backup leaves it out).
	HoldsData bool `json:"holds_data,omitempty"`
}

// BrowsePlace is a likely place of data on this computer.
type BrowsePlace struct {
	Path  string `json:"path"`
	Label string `json:"label"`
}

// BrowseListing is the answer of GET /v1/browse. With no path it lists no
// folder (Path ""): only the places.
type BrowseListing struct {
	Path      string        `json:"path"`
	Parent    string        `json:"parent,omitempty"`
	Entries   []BrowseEntry `json:"entries"` // never null
	Files     int           `json:"files"`   // regular files directly in Path
	Truncated bool          `json:"truncated"`
	Places    []BrowsePlace `json:"places"` // never null
}

// Size states (FolderSize.State).
const (
	SizeCounting = "counting"
	SizeDone     = "done"
	SizeCapped   = "capped" // more than Bytes and Files: the count stopped at a cap
	SizeError    = "error"
)

// FolderSize is what is known of one folder's size.
type FolderSize struct {
	Path  string `json:"path,omitempty"`
	State string `json:"state"`
	Bytes uint64 `json:"bytes"`
	Files uint64 `json:"files"`
	Error string `json:"error,omitempty"`
}

// SizeReport is the answer of GET /v1/sizes.
type SizeReport struct {
	Sizes []FolderSize `json:"sizes"` // never null; in the order asked
	Total FolderSize   `json:"total"`
	// FirstBackupS estimates the first backup of the total, in seconds,
	// from a backup this bwfd ran (0: no basis, say nothing).
	FirstBackupS int64 `json:"first_backup_s,omitempty"`
}

// MaxSizePaths is the most paths one GET /v1/sizes takes.
const MaxSizePaths = 64

// Space is the answer of GET /v1/space: the disk of the data folder, and
// on a server how much space to ask a friend for.
type Space struct {
	FreeBytes  uint64 `json:"free_bytes"`
	TotalBytes uint64 `json:"total_bytes"`
	// FreeError is set when the disk could not be read (Free is then 0).
	FreeError string `json:"free_error,omitempty"`
	// BackupsBytes is the size of this server's backups: the sets' local
	// repositories, and for a set with none yet its folders' size.
	BackupsBytes uint64 `json:"backups_bytes"`
	// Counting: a folder count still runs; BackupsBytes is a lower bound.
	Counting bool `json:"counting,omitempty"`
	// SuggestBytes is BackupsBytes times GrowthFactor rounded up to a
	// friendly size (SuggestQuota); 0 when there are no backups yet.
	SuggestBytes uint64 `json:"suggest_bytes"`
}

// GrowthFactor is the room for growth in a suggested quota.
const GrowthFactor = 1.5

// MinSuggestQuota is the least space ever suggested.
const MinSuggestQuota = 10_000_000_000

// friendlySteps are the friendly sizes per power of ten.
var friendlySteps = []float64{1, 1.5, 2, 3, 5, 7.5}

// SuggestQuota is backups × GrowthFactor rounded up to a friendly size
// (1, 1.5, 2, 3, 5 or 7.5 times a power of ten, in bytes: 150 GB, 2 TB),
// at least MinSuggestQuota; 0 for no backups.
func SuggestQuota(backups uint64) uint64 {
	if backups == 0 {
		return 0
	}
	want := float64(backups) * GrowthFactor
	if want < MinSuggestQuota {
		return MinSuggestQuota
	}
	for p := float64(1e9); p < 1e19; p *= 10 {
		for _, s := range friendlySteps {
			if v := s * p; v >= want {
				return uint64(v)
			}
		}
	}
	return MaxQuota
}

// SizeText is "about 84 GB in 31,000 files", "more than 1.2 TB in more
// than 1,000,000 files" (capped), "counting… (84 GB so far)" or "" for
// an error.
func SizeText(s FolderSize) string {
	files := FormatCount(s.Files) + plural(s.Files, " file", " files")
	switch s.State {
	case SizeDone:
		return "about " + FormatQuota(s.Bytes) + " in " + files
	case SizeCapped:
		return "more than " + FormatQuota(s.Bytes) + " in more than " + files
	case SizeCounting:
		if s.Files == 0 {
			return "counting…"
		}
		return "counting… (" + FormatQuota(s.Bytes) + " in " + files + " so far)"
	}
	return ""
}

// DurationText is an estimate in words: "about 3 hours", "about 20
// minutes", "less than a minute".
func DurationText(sec int64) string {
	d := time.Duration(sec) * time.Second
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < 90*time.Minute:
		m := int64(d.Round(time.Minute) / time.Minute)
		return fmt.Sprintf("about %d minute%s", m, map[bool]string{true: "", false: "s"}[m == 1])
	case d < 48*time.Hour:
		return fmt.Sprintf("about %d hours", int64(d.Round(time.Hour)/time.Hour))
	}
	return fmt.Sprintf("about %d days", int64(d.Round(24*time.Hour)/(24*time.Hour)))
}

// Browse calls GET /v1/browse; path "" asks for the places only.
func (c *Client) Browse(ctx context.Context, path string) (BrowseListing, error) {
	var out BrowseListing
	q := ""
	if path != "" {
		q = "?path=" + url.QueryEscape(path)
	}
	err := c.do(ctx, http.MethodGet, "/v1/browse"+q, nil, &out)
	return out, err
}

// Sizes calls GET /v1/sizes for paths; it starts the counts not running
// and answers at once with what is known.
func (c *Client) Sizes(ctx context.Context, paths []string) (SizeReport, error) {
	q := url.Values{}
	for _, p := range paths {
		q.Add("path", p)
	}
	var out SizeReport
	err := c.do(ctx, http.MethodGet, "/v1/sizes?"+q.Encode(), nil, &out)
	return out, err
}

// Space calls GET /v1/space.
func (c *Client) Space(ctx context.Context) (Space, error) {
	var out Space
	err := c.do(ctx, http.MethodGet, "/v1/space", nil, &out)
	return out, err
}
