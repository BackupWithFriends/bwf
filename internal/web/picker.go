package web

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The folder picker, presets and sizes in the forms that choose folders
// (contracts §32): the set form, the wizard's folders step, and a
// client's folders and backup pages.
//
// Without JavaScript everything is a post of the form itself: a folder's
// button (name "browse") opens it, a preset's button (name "preset")
// fills its folders, and the form comes back with every field as it
// was; nothing is saved until the form's own button. The ticks of the
// folders shown (names "pick" and "listed") are applied to the folder
// list on every post. app.js only makes this quicker: a tick changes the
// list at once, and sizes that are still being counted update by
// themselves.

// Picker navigation values of the "browse" button.
const (
	browseStart = ":start" // the likely places
	browseClose = ":close"
	browsePath  = ":path" // the folder typed in browse_path
)

// maxEntrySizes is how many folders of a listing get their size counted.
const maxEntrySizes = 64

// pickerData is the picker panel inside a form.
type pickerData struct {
	Open    bool
	Action  string // the form's action; the panel's buttons post there
	Listing localapi.BrowseListing
	Error   string
	Chosen  map[string]bool
	Sizes   map[string]localapi.FolderSize
}

// sizeLine is the size of the folders chosen, under the folder list.
type sizeLine struct {
	Text     string // "About 84 GB in 31,000 files"; "" when nothing is chosen
	Estimate string // "The first backup may take about 3 hours."; "" without a basis
	Counting bool
	Paths    []string // for app.js, which asks again while counting
}

// FormExtras are the picker, the presets and the size line of a form.
type FormExtras struct {
	Picker  pickerData
	Size    sizeLine
	Presets []localapi.FolderPreset // nil: an older bwfd
	Note    string                  // a preset's note, after it was applied
}

// pickerPost applies the ticks of the folders the form showed to sources
// and returns the navigation asked for ("" when none) and the preset
// asked for ("" when none). With either, the form is shown again and
// nothing is saved.
func pickerPost(r *http.Request, sources []string) (out []string, nav, preset string) {
	out = slices.Clone(sources)
	picked := r.PostForm["pick"]
	for _, p := range r.PostForm["listed"] {
		has := slices.Contains(out, p)
		switch want := slices.Contains(picked, p); {
		case want && !has:
			out = append(out, p)
		case !want && has:
			out = slices.DeleteFunc(out, func(q string) bool { return q == p })
		}
	}
	nav = strings.TrimSpace(r.PostFormValue("browse"))
	if nav == browsePath {
		// "Open" next to the typed path.
		if nav = strings.TrimSpace(r.PostFormValue("browse_path")); nav == "" {
			nav = browseStart
		}
	}
	return out, nav, r.PostFormValue("preset")
}

// extras builds the picker, presets and size line of a form showing
// sources; nav is the picker's navigation (from pickerPost) and action
// the form's action.
func (s *Server) extras(ctx context.Context, action, nav string, sources []string) FormExtras {
	var x FormExtras
	x.Picker = s.pickerView(ctx, action, nav, sources)
	x.Size = s.sizeLineOf(ctx, sources)
	if l, err := s.api.Presets(ctx); err == nil {
		x.Presets = l.What
	}
	return x
}

func (s *Server) pickerView(ctx context.Context, action, nav string, sources []string) pickerData {
	d := pickerData{Action: action, Chosen: map[string]bool{}}
	for _, p := range sources {
		d.Chosen[p] = true
	}
	if nav == "" || nav == browseClose {
		return d
	}
	d.Open = true
	path := nav
	if nav == browseStart {
		path = ""
	}
	l, err := s.api.Browse(ctx, path)
	if err != nil {
		_, d.Error = apiMessage(err)
		l, _ = s.api.Browse(ctx, "")
	}
	d.Listing = l
	var want []string
	for _, e := range l.Entries {
		if e.Selectable && len(want) < maxEntrySizes {
			want = append(want, e.Path)
		}
	}
	if len(want) > 0 {
		if rep, err := s.api.Sizes(ctx, want); err == nil {
			d.Sizes = map[string]localapi.FolderSize{}
			for _, sz := range rep.Sizes {
				d.Sizes[sz.Path] = sz
			}
		}
	}
	return d
}

// sizeLineOf asks for the size of sources (at most MaxSizePaths).
func (s *Server) sizeLineOf(ctx context.Context, sources []string) sizeLine {
	if len(sources) == 0 || len(sources) > localapi.MaxSizePaths {
		return sizeLine{}
	}
	rep, err := s.api.Sizes(ctx, sources)
	if err != nil {
		return sizeLine{}
	}
	return sizeLineFrom(rep, sources)
}

func sizeLineFrom(rep localapi.SizeReport, sources []string) sizeLine {
	l := sizeLine{Text: capitalize(localapi.SizeText(rep.Total)), Counting: rep.Total.State == localapi.SizeCounting, Paths: sources}
	if rep.FirstBackupS > 0 {
		l.Estimate = "The first backup may take " + localapi.DurationText(rep.FirstBackupS) + " (from the speed of an earlier backup here)."
	}
	return l
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// applyPreset adds a preset's folders and exclusions to the lists: a
// folder already chosen, or inside one, is not added again.
func applyPreset(p localapi.FolderPreset, sources, excludes []string) ([]string, []string) {
	outS, outX := slices.Clone(sources), slices.Clone(excludes)
	for _, src := range p.Sources {
		if !slices.ContainsFunc(outS, func(q string) bool { return q == src || strings.HasPrefix(src, strings.TrimRight(q, `/\`)+"/") }) {
			outS = append(outS, src)
		}
	}
	for _, x := range p.Excludes {
		if !slices.Contains(outX, x) {
			outX = append(outX, x)
		}
	}
	return outS, outX
}

// presetOf finds a preset among the form's; ok false when unknown.
func presetOf(list []localapi.FolderPreset, id string) (localapi.FolderPreset, bool) {
	for _, p := range list {
		if p.ID == id {
			return p, true
		}
	}
	return localapi.FolderPreset{}, false
}

// presetNote is what the form says after a preset was applied.
func presetNote(p localapi.FolderPreset) string {
	if len(p.Sources) == 0 {
		return "No " + strings.ToLower(p.Name) + " folder was found on this computer; choose the folders below."
	}
	msg := p.Name + ": added " + strings.Join(p.Sources, ", ")
	if len(p.Excludes) > 0 {
		msg += ", leaving out " + strings.Join(p.Excludes, ", ")
	}
	msg += ". Nothing is saved until you save the form."
	if p.Note != "" {
		msg += " " + p.Note
	}
	return msg
}

// foldersSizesJSON is GET /folders/sizes?path=P...: the size line and
// each folder's size, for app.js (contracts §32.5). It changes nothing.
func (s *Server) foldersSizesJSON(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	paths := r.URL.Query()["path"]
	type entry struct {
		Path     string `json:"path"`
		Text     string `json:"text"`
		Counting bool   `json:"counting"`
	}
	out := struct {
		Total    string  `json:"total"`
		Estimate string  `json:"estimate"`
		Counting bool    `json:"counting"`
		Sizes    []entry `json:"sizes"`
	}{Sizes: []entry{}}
	if len(paths) > 0 && len(paths) <= localapi.MaxSizePaths {
		ctx, cancel := apiCtx(r, apiDefault)
		defer cancel()
		if rep, err := s.api.Sizes(ctx, paths); err == nil {
			l := sizeLineFrom(rep, paths)
			out.Total, out.Estimate, out.Counting = l.Text, l.Estimate, l.Counting
			for _, sz := range rep.Sizes {
				out.Sizes = append(out.Sizes, entry{Path: sz.Path, Text: localapi.SizeText(sz), Counting: sz.State == localapi.SizeCounting})
			}
		}
	}
	b, _ := json.Marshal(out)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}
