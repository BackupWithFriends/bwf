package daemon

import (
	"context"
	"testing"

	"github.com/backupwithfriends/bwf/internal/folders"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestDeviceSuggestions: a device answers the suggestion and stores
// nothing; a box answers 409 wrong_role (contracts §28.3.2).
func TestDeviceSuggestions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	dev := w.newBox("laptop-a", deviceConfig)
	dev.d.suggestFolders = func() folders.Suggestion {
		return folders.Suggestion{Sources: []string{"/home/u/Documents"}, Excludes: []string{"/home/u/.cache"}}
	}
	got, err := dev.api.DeviceSuggestions(ctx)
	if err != nil || len(got.Sources) != 1 || got.Sources[0] != "/home/u/Documents" || got.Excludes[0] != "/home/u/.cache" {
		t.Fatalf("suggestions = %+v, %v", got, err)
	}
	ds, err := dev.api.DeviceSelf(ctx)
	if err != nil || len(ds.Sources) != 0 || len(ds.Excludes) != 0 {
		t.Errorf("a suggestion was stored: %+v, %v", ds, err)
	}
	if c := dev.d.store.Get().Device; c != nil && len(c.Sources) != 0 {
		t.Errorf("stored sources: %v", c.Sources)
	}
	// Nothing to suggest is empty lists, not null.
	dev.d.suggestFolders = func() folders.Suggestion { return folders.Suggestion{} }
	if got, err = dev.api.DeviceSuggestions(ctx); err != nil || got.Sources == nil || got.Excludes == nil {
		t.Errorf("empty suggestion = %+v, %v", got, err)
	}

	box := w.newBox("Home", nil)
	if _, err := box.api.DeviceSuggestions(ctx); !localapi.IsWrongRole(err) {
		t.Errorf("suggestions on a server: %v", err)
	}
}
