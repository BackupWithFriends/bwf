# fish completion for bwf. Install: bwf completion fish > ~/.config/fish/completions/bwf.fish
complete -c bwf -f
complete -c bwf -l data -r
complete -c bwf -l socket -r
complete -c bwf -n __fish_use_subcommand -a 'status setup invite accept friend partner unpair replace block unblock hold freeze unfreeze settings alerts set sets snapshots restore recovery web client device clients devices connect enrol enroll backup ls doctor diagnose service version help completion'
complete -c bwf -n '__fish_seen_subcommand_from status' -l json
complete -c bwf -n '__fish_seen_subcommand_from invite' -l cancel
complete -c bwf -n '__fish_seen_subcommand_from invite' -l json
complete -c bwf -n '__fish_seen_subcommand_from invite' -l message
complete -c bwf -n '__fish_seen_subcommand_from invite' -l quota
complete -c bwf -n '__fish_seen_subcommand_from invite' -l timeout
complete -c bwf -n '__fish_seen_subcommand_from invite' -l wait
complete -c bwf -n '__fish_seen_subcommand_from accept' -l json
complete -c bwf -n '__fish_seen_subcommand_from accept' -l no-wait
complete -c bwf -n '__fish_seen_subcommand_from accept' -l quota
complete -c bwf -n '__fish_seen_subcommand_from accept' -l without-proof
complete -c bwf -n '__fish_seen_subcommand_from friend partner; and not __fish_seen_subcommand_from rename' -a 'rename'
complete -c bwf -n '__fish_seen_subcommand_from friend partner' -l json
complete -c bwf -n '__fish_seen_subcommand_from unpair' -l confirm-name
complete -c bwf -n '__fish_seen_subcommand_from unpair' -l delete-now
complete -c bwf -n '__fish_seen_subcommand_from unpair' -l forget
complete -c bwf -n '__fish_seen_subcommand_from unpair' -l json
complete -c bwf -n '__fish_seen_subcommand_from unpair' -l override-freeze
complete -c bwf -n '__fish_seen_subcommand_from unpair' -l undo
complete -c bwf -n '__fish_seen_subcommand_from unpair' -l yes
complete -c bwf -n '__fish_seen_subcommand_from replace' -l cancel
complete -c bwf -n '__fish_seen_subcommand_from replace' -l confirm
complete -c bwf -n '__fish_seen_subcommand_from replace' -l decline
complete -c bwf -n '__fish_seen_subcommand_from replace' -l json
complete -c bwf -n '__fish_seen_subcommand_from replace' -l without-proof
complete -c bwf -n '__fish_seen_subcommand_from block' -l json
complete -c bwf -n '__fish_seen_subcommand_from block' -l yes
complete -c bwf -n '__fish_seen_subcommand_from unblock' -l json
complete -c bwf -n '__fish_seen_subcommand_from unblock' -l yes
complete -c bwf -n '__fish_seen_subcommand_from hold' -l confirm-name
complete -c bwf -n '__fish_seen_subcommand_from hold' -l json
complete -c bwf -n '__fish_seen_subcommand_from hold' -l override-freeze
complete -c bwf -n '__fish_seen_subcommand_from hold' -l set
complete -c bwf -n '__fish_seen_subcommand_from hold' -l there
complete -c bwf -n '__fish_seen_subcommand_from hold' -l yes
complete -c bwf -n '__fish_seen_subcommand_from freeze' -l here
complete -c bwf -n '__fish_seen_subcommand_from freeze' -l json
complete -c bwf -n '__fish_seen_subcommand_from freeze' -l there
complete -c bwf -n '__fish_seen_subcommand_from unfreeze' -l here
complete -c bwf -n '__fish_seen_subcommand_from unfreeze' -l json
complete -c bwf -n '__fish_seen_subcommand_from unfreeze' -l there
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-client-backup-old
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-device-backup-old
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-grace-lead
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-hold-burst
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-hold-burst-size
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-hold-burst-snapshots
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-hold-burst-week
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-quota-percent
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-smtp-from
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-smtp-host
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-smtp-insecure
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-smtp-password
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-smtp-port
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-smtp-to
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-smtp-user
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-snapshot-age
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-unreachable
complete -c bwf -n '__fish_seen_subcommand_from settings' -l alert-webhook
complete -c bwf -n '__fish_seen_subcommand_from settings' -l client-cap
complete -c bwf -n '__fish_seen_subcommand_from settings' -l client-default-quota
complete -c bwf -n '__fish_seen_subcommand_from settings' -l device-cap
complete -c bwf -n '__fish_seen_subcommand_from settings' -l device-default-quota
complete -c bwf -n '__fish_seen_subcommand_from settings' -l display-name
complete -c bwf -n '__fish_seen_subcommand_from settings' -l forwarder-bind
complete -c bwf -n '__fish_seen_subcommand_from settings' -l forwarder-port
complete -c bwf -n '__fish_seen_subcommand_from settings' -l local-endpoint
complete -c bwf -n '__fish_seen_subcommand_from settings' -l manual-endpoint
complete -c bwf -n '__fish_seen_subcommand_from settings' -l rendezvous
complete -c bwf -n '__fish_seen_subcommand_from settings' -l sets-per-friend
complete -c bwf -n '__fish_seen_subcommand_from settings' -l test-alert
complete -c bwf -n '__fish_seen_subcommand_from settings' -l udp-port
complete -c bwf -n '__fish_seen_subcommand_from settings' -l unpair-grace
complete -c bwf -n '__fish_seen_subcommand_from settings' -l web-allowed-hosts
complete -c bwf -n '__fish_seen_subcommand_from settings' -l web-listen
complete -c bwf -n '__fish_seen_subcommand_from alerts' -l json
complete -c bwf -n '__fish_seen_subcommand_from set sets; and not __fish_seen_subcommand_from create list show edit delete run purge purges fetch' -a 'create list show edit delete run purge purges fetch'
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l all-friends
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l at
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l every
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l exclude
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l home-only
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l jitter
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l json
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l keep
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l keep-daily
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l keep-monthly
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l keep-weekly
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l keep-yearly
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l label
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l paused
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l preset
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l source
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from create' -l to
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from list' -l json
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from show' -l json
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l all-friends
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l at
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l every
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l exclude
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l home-only
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l jitter
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l json
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l keep
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l keep-daily
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l keep-monthly
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l keep-weekly
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l keep-yearly
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l label
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l no-excludes
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l pause
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l paused
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l preset
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l resume
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l source
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from edit' -l to
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from delete' -l json
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from delete' -l purge-friends
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from run' -l json
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from run' -l timeout
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from run' -l wait
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from purge' -l cancel
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from purge' -l from
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from purge' -l json
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from purges' -l json
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from fetch' -l from
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from fetch' -l json
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from fetch' -l timeout
complete -c bwf -n '__fish_seen_subcommand_from set sets; and __fish_seen_subcommand_from fetch' -l wait
complete -c bwf -n '__fish_seen_subcommand_from snapshots' -l from
complete -c bwf -n '__fish_seen_subcommand_from snapshots' -l json
complete -c bwf -n '__fish_seen_subcommand_from restore; and not __fish_seen_subcommand_from status' -a 'status'
complete -c bwf -n '__fish_seen_subcommand_from restore' -l cancel
complete -c bwf -n '__fish_seen_subcommand_from restore' -l force
complete -c bwf -n '__fish_seen_subcommand_from restore' -l from
complete -c bwf -n '__fish_seen_subcommand_from restore' -l include
complete -c bwf -n '__fish_seen_subcommand_from restore' -l json
complete -c bwf -n '__fish_seen_subcommand_from restore' -l plan
complete -c bwf -n '__fish_seen_subcommand_from restore' -l snapshot
complete -c bwf -n '__fish_seen_subcommand_from restore' -l target
complete -c bwf -n '__fish_seen_subcommand_from restore' -l timeout
complete -c bwf -n '__fish_seen_subcommand_from restore' -l to
complete -c bwf -n '__fish_seen_subcommand_from restore' -l wait
complete -c bwf -n '__fish_seen_subcommand_from recovery; and not __fish_seen_subcommand_from status init show confirm import remote-sets adopt password' -a 'status init show confirm import remote-sets adopt password'
complete -c bwf -n '__fish_seen_subcommand_from recovery' -l from
complete -c bwf -n '__fish_seen_subcommand_from recovery' -l json
complete -c bwf -n '__fish_seen_subcommand_from recovery' -l to
complete -c bwf -n '__fish_seen_subcommand_from web; and not __fish_seen_subcommand_from status token password logout-all open acme' -a 'status token password logout-all open acme'
complete -c bwf -n '__fish_seen_subcommand_from web' -l json
complete -c bwf -n '__fish_seen_subcommand_from web; and __fish_seen_subcommand_from acme' -l accept-terms
complete -c bwf -n '__fish_seen_subcommand_from web; and __fish_seen_subcommand_from acme' -l challenge
complete -c bwf -n '__fish_seen_subcommand_from web; and __fish_seen_subcommand_from acme' -l directory
complete -c bwf -n '__fish_seen_subcommand_from web; and __fish_seen_subcommand_from acme' -l email
complete -c bwf -n '__fish_seen_subcommand_from web; and __fish_seen_subcommand_from acme' -l json
complete -c bwf -n '__fish_seen_subcommand_from client device; and not __fish_seen_subcommand_from add confirm cancel dismiss list show rename edit revoke' -a 'add confirm cancel dismiss list show rename edit revoke'
complete -c bwf -n '__fish_seen_subcommand_from client device' -l json
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from add' -l all-friends
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from add' -l expires
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from add' -l home-only
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from add' -l json
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from add' -l no-wait
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from add' -l quota
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from add' -l set
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from add' -l timeout
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from add' -l to
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from add' -l wait
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from edit' -l backup-old-days
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from edit' -l json
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from edit' -l quota
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from revoke' -l confirm-name
complete -c bwf -n '__fish_seen_subcommand_from client device; and __fish_seen_subcommand_from revoke' -l json
complete -c bwf -n '__fish_seen_subcommand_from clients devices' -l json
complete -c bwf -n '__fish_seen_subcommand_from connect enrol enroll; and not __fish_seen_subcommand_from status' -a 'status'
complete -c bwf -n '__fish_seen_subcommand_from connect enrol enroll' -l cancel
complete -c bwf -n '__fish_seen_subcommand_from connect enrol enroll' -l forget
complete -c bwf -n '__fish_seen_subcommand_from connect enrol enroll' -l json
complete -c bwf -n '__fish_seen_subcommand_from backup; and not __fish_seen_subcommand_from now edit history' -a 'now edit history'
complete -c bwf -n '__fish_seen_subcommand_from backup' -l json
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from now' -l json
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from now' -l timeout
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from now' -l wait
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l at
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l every
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l exclude
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l jitter
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l json
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l no-excludes
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l pause
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l resume
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l source
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l suggested
complete -c bwf -n '__fish_seen_subcommand_from backup; and __fish_seen_subcommand_from edit' -l window
complete -c bwf -n '__fish_seen_subcommand_from ls' -l json
complete -c bwf -n '__fish_seen_subcommand_from doctor' -l fix
complete -c bwf -n '__fish_seen_subcommand_from doctor' -l json
complete -c bwf -n '__fish_seen_subcommand_from doctor' -l yes
complete -c bwf -n '__fish_seen_subcommand_from diagnose' -l json
complete -c bwf -n '__fish_seen_subcommand_from service; and not __fish_seen_subcommand_from account role' -a 'account role'
complete -c bwf -n '__fish_seen_subcommand_from completion; and not __fish_seen_subcommand_from bash zsh fish powershell' -a 'bash zsh fish powershell'
