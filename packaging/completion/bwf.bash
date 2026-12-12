# bash completion for bwf. Install: bwf completion bash > /etc/bash_completion.d/bwf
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
    flags="--data --socket"
    case "$cmd" in
    status)
        subs=""
        flags="--data --socket --json"
        ;;
    invite)
        subs=""
        flags="--data --socket --cancel --json --message --quota --timeout --wait"
        ;;
    accept)
        subs=""
        flags="--data --socket --json --no-wait --quota --without-proof"
        ;;
    friend|partner)
        subs="rename"
        flags="--data --socket --json"
        ;;
    unpair)
        subs=""
        flags="--data --socket --confirm-name --delete-now --forget --json --override-freeze --undo --yes"
        ;;
    replace)
        subs=""
        flags="--data --socket --cancel --confirm --decline --json --without-proof"
        ;;
    block)
        subs=""
        flags="--data --socket --json --yes"
        ;;
    unblock)
        subs=""
        flags="--data --socket --json --yes"
        ;;
    hold)
        subs=""
        flags="--data --socket --confirm-name --json --override-freeze --set --there --yes"
        ;;
    freeze)
        subs=""
        flags="--data --socket --here --json --there"
        ;;
    unfreeze)
        subs=""
        flags="--data --socket --here --json --there"
        ;;
    settings)
        subs=""
        flags="--data --socket --alert-client-backup-old --alert-device-backup-old --alert-grace-lead --alert-hold-burst --alert-hold-burst-size --alert-hold-burst-snapshots --alert-hold-burst-week --alert-quota-percent --alert-smtp-from --alert-smtp-host --alert-smtp-insecure --alert-smtp-password --alert-smtp-port --alert-smtp-to --alert-smtp-user --alert-snapshot-age --alert-unreachable --alert-webhook --client-cap --client-default-quota --device-cap --device-default-quota --display-name --forwarder-bind --forwarder-port --local-endpoint --manual-endpoint --rendezvous --sets-per-friend --test-alert --udp-port --unpair-grace --web-allowed-hosts --web-listen"
        ;;
    alerts)
        subs=""
        flags="--data --socket --json"
        ;;
    set|sets)
        subs="create list show edit delete run purge purges fetch"
        flags="--data --socket"
        case "$sub" in
            create) flags="--data --socket --all-friends --at --every --exclude --home-only --jitter --json --keep --keep-daily --keep-monthly --keep-weekly --keep-yearly --label --paused --preset --source --to" ;;
            list) flags="--data --socket --json" ;;
            show) flags="--data --socket --json" ;;
            edit) flags="--data --socket --all-friends --at --every --exclude --home-only --jitter --json --keep --keep-daily --keep-monthly --keep-weekly --keep-yearly --label --no-excludes --pause --paused --preset --resume --source --to" ;;
            delete) flags="--data --socket --json --purge-friends" ;;
            run) flags="--data --socket --json --timeout --wait" ;;
            purge) flags="--data --socket --cancel --from --json" ;;
            purges) flags="--data --socket --json" ;;
            fetch) flags="--data --socket --from --json --timeout --wait" ;;
        esac
        ;;
    snapshots)
        subs=""
        flags="--data --socket --from --json"
        ;;
    restore)
        subs="status"
        flags="--data --socket --cancel --force --from --include --json --plan --snapshot --target --timeout --to --wait"
        ;;
    recovery)
        subs="status init show confirm import remote-sets adopt password"
        flags="--data --socket --from --json --to"
        ;;
    web)
        subs="status token password logout-all open acme"
        flags="--data --socket --json"
        case "$sub" in
            acme) flags="--data --socket --accept-terms --challenge --directory --email --json" ;;
        esac
        ;;
    client|device)
        subs="add confirm cancel dismiss list show rename edit revoke"
        flags="--data --socket --json"
        case "$sub" in
            add) flags="--data --socket --all-friends --expires --home-only --json --no-wait --quota --set --timeout --to --wait" ;;
            edit) flags="--data --socket --backup-old-days --json --quota" ;;
            revoke) flags="--data --socket --confirm-name --json" ;;
        esac
        ;;
    clients|devices)
        subs=""
        flags="--data --socket --json"
        ;;
    connect|enrol|enroll)
        subs="status"
        flags="--data --socket --cancel --forget --json"
        ;;
    backup)
        subs="now edit history"
        flags="--data --socket --json"
        case "$sub" in
            now) flags="--data --socket --json --timeout --wait" ;;
            edit) flags="--data --socket --at --every --exclude --jitter --json --no-excludes --pause --resume --source --suggested --window" ;;
        esac
        ;;
    ls)
        subs=""
        flags="--data --socket --json"
        ;;
    doctor)
        subs=""
        flags="--data --socket --fix --json --yes"
        ;;
    diagnose)
        subs=""
        flags="--data --socket --json"
        ;;
    service)
        subs="account role"
        flags="--data --socket"
        ;;
    completion)
        subs="bash zsh fish powershell"
        flags="--data --socket"
        ;;
    esac

    if [[ -z "$cmd" && "$cur" != -* ]]; then
        COMPREPLY=($(compgen -W "status setup invite accept friend partner unpair replace block unblock hold freeze unfreeze settings alerts set sets snapshots restore recovery web client device clients devices connect enrol enroll backup ls doctor diagnose service version help completion" -- "$cur"))
    elif [[ "$cur" == -* ]]; then
        COMPREPLY=($(compgen -W "$flags" -- "$cur"))
    elif [[ -n "$subs" && -z "$sub" ]]; then
        COMPREPLY=($(compgen -W "$subs" -- "$cur"))
    fi
}
complete -F _bwf bwf
