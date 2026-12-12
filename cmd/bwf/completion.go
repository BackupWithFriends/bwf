package main

import (
	"fmt"
	"sort"
	"strings"
)

// bwf completion bash|zsh|fish|powershell prints a script that completes
// commands, subcommands and flags (contracts §32.9). The words come from
// the two tables below; completion_test.go checks them against the
// dispatch function and the flag sets the commands really register.

// compCommand is a command with its older or shorter names and its
// subcommands (the words after the command that choose what it does).
type compCommand struct {
	name    string
	aliases []string
	subs    []string
}

// completionCommands are the commands dispatch accepts, in the order the
// help lists them. Every name in dispatch's switch must be here.
var completionCommands = []compCommand{
	{name: "status"},
	{name: "setup"},
	{name: "invite"},
	{name: "accept"},
	{name: "friend", aliases: []string{"partner"}, subs: []string{"rename"}},
	{name: "unpair"},
	{name: "replace"},
	{name: "block"},
	{name: "unblock"},
	{name: "hold"},
	{name: "freeze"},
	{name: "unfreeze"},
	{name: "settings"},
	{name: "alerts"},
	{name: "set", aliases: []string{"sets"}, subs: []string{"create", "list", "show", "edit", "delete", "run", "purge", "purges", "fetch"}},
	{name: "snapshots"},
	{name: "restore", subs: []string{"status"}},
	{name: "recovery", subs: []string{"status", "init", "show", "confirm", "import", "remote-sets", "adopt", "password"}},
	{name: "web", subs: []string{"status", "token", "password", "logout-all", "open", "acme"}},
	{name: "client", aliases: []string{"device"}, subs: []string{"add", "confirm", "cancel", "dismiss", "list", "show", "rename", "edit", "revoke"}},
	{name: "clients", aliases: []string{"devices"}},
	{name: "connect", aliases: []string{"enrol", "enroll"}, subs: []string{"status"}},
	{name: "backup", subs: []string{"now", "edit", "history"}},
	{name: "ls"},
	{name: "doctor"},
	{name: "diagnose"},
	{name: "service", subs: []string{"account", "role"}},
	{name: "version"},
	{name: "help"},
	{name: "completion", subs: []string{"bash", "zsh", "fish", "powershell"}},
}

// completionGlobalFlags are accepted by every command.
var completionGlobalFlags = []string{"data", "socket"}

// completionFlagsOf is the flags of the key "COMMAND" or "COMMAND SUB",
// else of the command: what the shell offers after a "-".
func completionFlagsOf(cmd, sub string) []string {
	if f, ok := completionFlags[cmd+" "+sub]; ok && sub != "" {
		return f
	}
	return completionFlags[cmd]
}

// dashed is "--" + each flag, the global flags first.
func dashed(flags []string) []string {
	out := []string{}
	for _, f := range append(append([]string{}, completionGlobalFlags...), flags...) {
		out = append(out, "--"+f)
	}
	return out
}

func (cc compCommand) names() []string { return append([]string{cc.name}, cc.aliases...) }

// completion is `bwf completion bash|zsh|fish|powershell`.
func (c *cli) completion(g globals, args []string) error {
	fs := c.newFlagSet("completion", &g)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf completion bash|zsh|fish|powershell")
	}
	var script string
	switch pos[0] {
	case "bash":
		script = completionBash()
	case "zsh":
		script = completionZsh()
	case "fish":
		script = completionFish()
	case "powershell":
		script = completionPowerShell()
	default:
		return usagef("unknown shell %q; use bash, zsh, fish or powershell", pos[0])
	}
	_, err = fmt.Fprint(c.out, script)
	return err
}

// shellCase is the case statement shared by the bash and zsh scripts: it
// sets subs and flags from $cmd and $sub.
func shellCase(indent string) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, indent+format+"\n", a...) }
	w(`case "$cmd" in`)
	for _, cc := range completionCommands {
		if len(cc.subs) == 0 && len(completionFlagsOf(cc.name, "")) == 0 {
			continue
		}
		w(`%s)`, strings.Join(cc.names(), "|"))
		w(`    subs="%s"`, strings.Join(cc.subs, " "))
		w(`    flags="%s"`, strings.Join(dashed(completionFlagsOf(cc.name, "")), " "))
		var subCases []string
		for _, s := range cc.subs {
			if f, ok := completionFlags[cc.name+" "+s]; ok {
				subCases = append(subCases, fmt.Sprintf(`%s) flags="%s" ;;`, s, strings.Join(dashed(f), " ")))
			}
		}
		if len(subCases) > 0 {
			w(`    case "$sub" in`)
			for _, s := range subCases {
				w(`        %s`, s)
			}
			w(`    esac`)
		}
		w(`    ;;`)
	}
	w(`esac`)
	return b.String()
}

func commandWords() string {
	var all []string
	for _, cc := range completionCommands {
		all = append(all, cc.names()...)
	}
	return strings.Join(all, " ")
}

func completionBash() string {
	return `# bash completion for bwf. Install: bwf completion bash > /etc/bash_completion.d/bwf
# or, for one session: source <(bwf completion bash)
_bwf() {
    local cur cmd="" sub="" i w subs="" flags=""
    cur="${COMP_WORDS[COMP_CWORD]}"
    COMPREPLY=()
    for ((i = 1; i < COMP_CWORD; i++)); do
        w="${COMP_WORDS[i]}"
        case "$w" in
            --data|--socket) i=$((i + 1)) ;;
            -*) ;;
            *)
                if [[ -z "$cmd" ]]; then
                    cmd="$w"
                elif [[ -z "$sub" ]]; then
                    sub="$w"
                fi
                ;;
        esac
    done
    flags="` + strings.Join(dashed(nil), " ") + `"
` + shellCase("    ") + `
    if [[ -z "$cmd" && "$cur" != -* ]]; then
        COMPREPLY=($(compgen -W "` + commandWords() + `" -- "$cur"))
    elif [[ "$cur" == -* ]]; then
        COMPREPLY=($(compgen -W "$flags" -- "$cur"))
    elif [[ -n "$subs" && -z "$sub" ]]; then
        COMPREPLY=($(compgen -W "$subs" -- "$cur"))
    fi
}
complete -F _bwf bwf
`
}

func completionZsh() string {
	return `#compdef bwf
# zsh completion for bwf. Install: bwf completion zsh > "${fpath[1]}/_bwf"
# or, for one session: source <(bwf completion zsh)
_bwf() {
    local cur="${words[CURRENT]}" cmd="" sub="" i w subs="" flags=""
    local -a candidates
    for ((i = 2; i < CURRENT; i++)); do
        w="${words[i]}"
        case "$w" in
            --data|--socket) i=$((i + 1)) ;;
            -*) ;;
            *)
                if [[ -z "$cmd" ]]; then
                    cmd="$w"
                elif [[ -z "$sub" ]]; then
                    sub="$w"
                fi
                ;;
        esac
    done
    flags="` + strings.Join(dashed(nil), " ") + `"
` + shellCase("    ") + `
    if [[ -z "$cmd" && "$cur" != -* ]]; then
        candidates=(` + commandWords() + `)
    elif [[ "$cur" == -* ]]; then
        candidates=(${=flags})
    elif [[ -n "$subs" && -z "$sub" ]]; then
        candidates=(${=subs})
    else
        _files
        return
    fi
    compadd -a candidates
}
if [ "$funcstack[1]" = "_bwf" ]; then
    _bwf "$@"
else
    compdef _bwf bwf
fi
`
}

func fishFlag(f string) string {
	if len(f) == 1 {
		return "-s " + f
	}
	return "-l " + f
}

func completionFish() string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("# fish completion for bwf. Install: bwf completion fish > ~/.config/fish/completions/bwf.fish")
	w("complete -c bwf -f")
	for _, f := range completionGlobalFlags {
		w("complete -c bwf %s -r", fishFlag(f))
	}
	w("complete -c bwf -n __fish_use_subcommand -a '%s'", commandWords())
	for _, cc := range completionCommands {
		names := strings.Join(cc.names(), " ")
		seen := fmt.Sprintf("__fish_seen_subcommand_from %s", names)
		if len(cc.subs) > 0 {
			subs := strings.Join(cc.subs, " ")
			w("complete -c bwf -n '%s; and not __fish_seen_subcommand_from %s' -a '%s'", seen, subs, subs)
		}
		for _, f := range completionFlagsOf(cc.name, "") {
			w("complete -c bwf -n '%s' %s", seen, fishFlag(f))
		}
		for _, s := range cc.subs {
			for _, f := range completionFlags[cc.name+" "+s] {
				w("complete -c bwf -n '%s; and __fish_seen_subcommand_from %s' %s", seen, s, fishFlag(f))
			}
		}
	}
	return b.String()
}

func completionPowerShell() string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	list := func(words []string) string {
		q := make([]string, len(words))
		for i, s := range words {
			q[i] = "'" + s + "'"
		}
		return "@(" + strings.Join(q, ", ") + ")"
	}
	w("# PowerShell completion for bwf. Add it to your profile ($PROFILE):")
	w("#   bwf completion powershell | Out-String | Invoke-Expression")
	w("$script:bwfCommands = %s", list(strings.Fields(commandWords())))
	w("$script:bwfAliases = @{")
	for _, cc := range completionCommands {
		for _, a := range cc.aliases {
			w("    '%s' = '%s'", a, cc.name)
		}
	}
	w("}")
	w("$script:bwfSubs = @{")
	for _, cc := range completionCommands {
		if len(cc.subs) > 0 {
			w("    '%s' = %s", cc.name, list(cc.subs))
		}
	}
	w("}")
	w("$script:bwfFlags = @{")
	keys := make([]string, 0, len(completionFlags))
	for k := range completionFlags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		w("    '%s' = %s", k, list(dashed(completionFlags[k])))
	}
	w("}")
	w("$script:bwfGlobalFlags = %s", list(dashed(nil)))
	w(`Register-ArgumentCompleter -Native -CommandName bwf -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)
    $words = @($commandAst.CommandElements | Select-Object -Skip 1 | ForEach-Object { $_.ToString() })
    if ($wordToComplete -ne '' -and $words.Count -gt 0) {
        $words = @($words | Select-Object -First ($words.Count - 1))
    }
    $cmd = ''
    $sub = ''
    for ($i = 0; $i -lt $words.Count; $i++) {
        $word = $words[$i]
        if ($word -eq '--data' -or $word -eq '--socket') { $i++; continue }
        if ($word.StartsWith('-')) { continue }
        if ($cmd -eq '') { $cmd = $word } elseif ($sub -eq '') { $sub = $word }
    }
    if ($script:bwfAliases.ContainsKey($cmd)) { $cmd = $script:bwfAliases[$cmd] }
    $candidates = @()
    if ($wordToComplete.StartsWith('-')) {
        $candidates = $script:bwfGlobalFlags
        if ($script:bwfFlags.ContainsKey("$cmd $sub")) { $candidates = $script:bwfFlags["$cmd $sub"] }
        elseif ($script:bwfFlags.ContainsKey($cmd)) { $candidates = $script:bwfFlags[$cmd] }
    } elseif ($cmd -eq '') {
        $candidates = $script:bwfCommands
    } elseif ($sub -eq '' -and $script:bwfSubs.ContainsKey($cmd)) {
        $candidates = $script:bwfSubs[$cmd]
    }
    $candidates | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object {
        [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)
    }
}`)
	return b.String()
}
