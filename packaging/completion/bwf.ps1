# PowerShell completion for bwf. Add it to your profile ($PROFILE):
#   bwf completion powershell | Out-String | Invoke-Expression
$script:bwfCommands = @('status', 'setup', 'invite', 'accept', 'friend', 'partner', 'unpair', 'replace', 'block', 'unblock', 'hold', 'freeze', 'unfreeze', 'settings', 'alerts', 'set', 'sets', 'snapshots', 'restore', 'recovery', 'web', 'client', 'device', 'clients', 'devices', 'connect', 'enrol', 'enroll', 'backup', 'ls', 'doctor', 'diagnose', 'service', 'version', 'help', 'completion')
$script:bwfAliases = @{
    'partner' = 'friend'
    'sets' = 'set'
    'device' = 'client'
    'devices' = 'clients'
    'enrol' = 'connect'
    'enroll' = 'connect'
}
$script:bwfSubs = @{
    'friend' = @('rename')
    'set' = @('create', 'list', 'show', 'edit', 'delete', 'run', 'purge', 'purges', 'fetch')
    'restore' = @('status')
    'recovery' = @('status', 'init', 'show', 'confirm', 'import', 'remote-sets', 'adopt', 'password')
    'web' = @('status', 'token', 'password', 'logout-all', 'open', 'acme')
    'client' = @('add', 'confirm', 'cancel', 'dismiss', 'list', 'show', 'rename', 'edit', 'revoke')
    'connect' = @('status')
    'backup' = @('now', 'edit', 'history')
    'service' = @('account', 'role')
    'completion' = @('bash', 'zsh', 'fish', 'powershell')
}
$script:bwfFlags = @{
    'accept' = @('--data', '--socket', '--json', '--no-wait', '--quota', '--without-proof')
    'alerts' = @('--data', '--socket', '--json')
    'backup' = @('--data', '--socket', '--json')
    'backup edit' = @('--data', '--socket', '--at', '--every', '--exclude', '--jitter', '--json', '--no-excludes', '--pause', '--resume', '--source', '--suggested', '--window')
    'backup now' = @('--data', '--socket', '--json', '--timeout', '--wait')
    'block' = @('--data', '--socket', '--json', '--yes')
    'client' = @('--data', '--socket', '--json')
    'client add' = @('--data', '--socket', '--all-friends', '--expires', '--home-only', '--json', '--no-wait', '--quota', '--set', '--timeout', '--to', '--wait')
    'client edit' = @('--data', '--socket', '--backup-old-days', '--json', '--quota')
    'client revoke' = @('--data', '--socket', '--confirm-name', '--json')
    'clients' = @('--data', '--socket', '--json')
    'connect' = @('--data', '--socket', '--cancel', '--forget', '--json')
    'diagnose' = @('--data', '--socket', '--json')
    'doctor' = @('--data', '--socket', '--fix', '--json', '--yes')
    'freeze' = @('--data', '--socket', '--here', '--json', '--there')
    'friend' = @('--data', '--socket', '--json')
    'hold' = @('--data', '--socket', '--confirm-name', '--json', '--override-freeze', '--set', '--there', '--yes')
    'invite' = @('--data', '--socket', '--cancel', '--json', '--message', '--quota', '--timeout', '--wait')
    'ls' = @('--data', '--socket', '--json')
    'recovery' = @('--data', '--socket', '--from', '--json', '--to')
    'replace' = @('--data', '--socket', '--cancel', '--confirm', '--decline', '--json', '--without-proof')
    'restore' = @('--data', '--socket', '--cancel', '--force', '--from', '--include', '--json', '--plan', '--snapshot', '--target', '--timeout', '--to', '--wait')
    'set create' = @('--data', '--socket', '--all-friends', '--at', '--every', '--exclude', '--home-only', '--jitter', '--json', '--keep', '--keep-daily', '--keep-monthly', '--keep-weekly', '--keep-yearly', '--label', '--paused', '--preset', '--source', '--to')
    'set delete' = @('--data', '--socket', '--json', '--purge-friends')
    'set edit' = @('--data', '--socket', '--all-friends', '--at', '--every', '--exclude', '--home-only', '--jitter', '--json', '--keep', '--keep-daily', '--keep-monthly', '--keep-weekly', '--keep-yearly', '--label', '--no-excludes', '--pause', '--paused', '--preset', '--resume', '--source', '--to')
    'set fetch' = @('--data', '--socket', '--from', '--json', '--timeout', '--wait')
    'set list' = @('--data', '--socket', '--json')
    'set purge' = @('--data', '--socket', '--cancel', '--from', '--json')
    'set purges' = @('--data', '--socket', '--json')
    'set run' = @('--data', '--socket', '--json', '--timeout', '--wait')
    'set show' = @('--data', '--socket', '--json')
    'settings' = @('--data', '--socket', '--alert-client-backup-old', '--alert-device-backup-old', '--alert-grace-lead', '--alert-hold-burst', '--alert-hold-burst-size', '--alert-hold-burst-snapshots', '--alert-hold-burst-week', '--alert-quota-percent', '--alert-smtp-from', '--alert-smtp-host', '--alert-smtp-insecure', '--alert-smtp-password', '--alert-smtp-port', '--alert-smtp-to', '--alert-smtp-user', '--alert-snapshot-age', '--alert-unreachable', '--alert-webhook', '--client-cap', '--client-default-quota', '--device-cap', '--device-default-quota', '--display-name', '--forwarder-bind', '--forwarder-port', '--local-endpoint', '--manual-endpoint', '--rendezvous', '--sets-per-friend', '--test-alert', '--udp-port', '--unpair-grace', '--web-allowed-hosts', '--web-listen')
    'snapshots' = @('--data', '--socket', '--from', '--json')
    'status' = @('--data', '--socket', '--json')
    'unblock' = @('--data', '--socket', '--json', '--yes')
    'unfreeze' = @('--data', '--socket', '--here', '--json', '--there')
    'unpair' = @('--data', '--socket', '--confirm-name', '--delete-now', '--forget', '--json', '--override-freeze', '--undo', '--yes')
    'web' = @('--data', '--socket', '--json')
    'web acme' = @('--data', '--socket', '--accept-terms', '--challenge', '--directory', '--email', '--json')
}
$script:bwfGlobalFlags = @('--data', '--socket')
Register-ArgumentCompleter -Native -CommandName bwf -ScriptBlock {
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
}
