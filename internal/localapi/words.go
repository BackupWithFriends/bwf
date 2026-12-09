package localapi

// Words for values that the API keeps (contracts §30.2) but that people
// read: the event kinds and a client's run kinds.

// eventKindWords names each event kind (Event.Kind) for the web UI's
// list of recent events. The daemon's test checks that every kind it
// sends has a word.
var eventKindWords = map[string]string{
	"started":          "Start",
	"rendezvous":       "Meeting point",
	"network":          "Network",
	"address":          "Address",
	"publish_failed":   "Publishing addresses",
	"installed":        "Friend's addresses",
	"connected":        "Connected",
	"disconnected":     "Disconnected",
	"not_connected":    "Not connected",
	"blob_rejected":    "Rejected message",
	"forwarder":        "Forwarder",
	"storage":          "Storage",
	"version_mismatch": "Version",
	"alert":            "Alert",
	"alert_delivery":   "Alert delivery",
	"sets":             "Backup sets",
	"recovery":         "Recovery",
	"restic":           "restic",
	"backup":           "Backup",
	"mirror":           "Friend's copy",
	"scrub":            "Data check",
	"restore":          "Restore",
	"hold":             "Delete hold",
	"friend":           "Friend renamed",
	"unpair":           "Ending a pairing",
	"replace":          "Replacement",
	"fetch":            "Bringing a set home",
	"web":              "Web UI",
	"devices":          "Clients",       // a server's clients
	"device":           "This computer", // a client: its server and its runs
}

// EventKindWord is an event kind in words; an unknown kind (from a newer
// daemon) is shown as it is.
func EventKindWord(kind string) string {
	if w, ok := eventKindWords[kind]; ok {
		return w
	}
	return kind
}

// HistoryKindWord is why a client's backup ran (a history entry's Kind:
// "scheduled", "catch_up", "now" or "retry"), in words.
func HistoryKindWord(kind string) string {
	if kind == "catch_up" {
		return "catch-up"
	}
	return kind
}
