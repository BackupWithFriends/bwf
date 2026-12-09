# scripts/windows-smoke.ps1: checks a Windows install of bwf (contracts 28.8.3).
#
# Run it in PowerShell after installing the MSI, from a copy of the repository:
#   powershell -ExecutionPolicy Bypass -File scripts\windows-smoke.ps1
#
# It makes no change. It prints one line per check (OK, FAIL or INFO) and,
# after a failure, what to do next. It exits 1 if any check failed.

$ErrorActionPreference = 'Continue'
$script:failed = 0

function Say($tag, $text) { Write-Host ("{0,-4} {1}" -f $tag, $text) }
function Ok($text) { Say 'OK' $text }
function Info($text) { Say 'INFO' $text }
function Fail($text, $fix) {
    $script:failed++
    Say 'FAIL' $text
    if ($fix) { Write-Host ("     Fix: {0}" -f $fix) }
}

$install = Join-Path $env:LOCALAPPDATA 'Programs\bwf'
$bwf = Join-Path $install 'bwf.exe'
$restic = Join-Path $install 'restic.exe'

# 1. The install folder holds the four programs.
$missing = @()
foreach ($n in 'bwf.exe', 'bwfd.exe', 'bwf-tray.exe', 'restic.exe') {
    if (-not (Test-Path -LiteralPath (Join-Path $install $n))) { $missing += $n }
}
if ($missing.Count -eq 0) {
    Ok ("Install folder {0} holds bwf.exe, bwfd.exe, bwf-tray.exe and restic.exe." -f $install)
} else {
    Fail ("Install folder {0} lacks: {1}." -f $install, ($missing -join ', ')) 'Install the bwf MSI again.'
}

# 2. restic.exe is the pinned version.
if (Test-Path -LiteralPath $restic) {
    $v = (& $restic version 2>&1 | Select-Object -First 1)
    if ("$v" -match 'restic 0\.18\.1') { Ok "restic.exe says: $v" }
    else { Fail "restic.exe version is not 0.18.1: $v" 'Install the bwf MSI again.' }
} else {
    Fail 'restic.exe was not found, so its version cannot be checked.' 'Install the bwf MSI again.'
}

# 3. bwf is on PATH.
$cmd = Get-Command bwf -ErrorAction SilentlyContinue
if ($cmd) { Ok ("bwf is on PATH: {0}" -f $cmd.Source) }
else { Fail 'bwf is not on PATH.' 'Open a new PowerShell window (the installer changed PATH).' }
$bwfRun = $bwf
if ($cmd) { $bwfRun = $cmd.Source }

# 4. Start at login.
$runKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
$runVal = Get-ItemProperty -Path $runKey -Name 'bwf-tray' -ErrorAction SilentlyContinue
if ($runVal) { Ok 'Start at login is on (the Run value bwf-tray exists).' }
else { Info 'Start at login is off (no Run value bwf-tray).' }

# 5. The tray runs.
if (Get-Process -Name 'bwf-tray' -ErrorAction SilentlyContinue) { Ok 'bwf-tray is running.' }
else { Fail 'bwf-tray is not running.' 'Start bwf from the Start menu, then run this script again.' }

# 6. bwfd answers: bwf status exits 0 within 30 s.
$answered = $false
for ($i = 0; $i -lt 30; $i++) {
    & $bwfRun status *> $null
    if ($LASTEXITCODE -eq 0) { $answered = $true; break }
    Start-Sleep -Seconds 1
}
if ($answered) { Ok 'bwfd answers (bwf status exits 0).' }
else { Fail 'bwfd does not answer (bwf status did not exit 0 within 30 seconds).' 'Choose Start bwf in the tray menu, wait a moment, then run this script again.' }

# 7. bwf doctor, as it is.
Write-Host '--- bwf doctor ---'
& $bwfRun doctor
$doctorCode = $LASTEXITCODE
Write-Host '------------------'
if ($doctorCode -eq 0) { Ok 'bwf doctor exits 0.' }
else { Fail ("bwf doctor exits {0}." -f $doctorCode) 'Read the FAIL lines above and do what they say.' }

# 8. The log: its last 20 lines, without any line that holds a secret.
$log = Join-Path $env:LOCALAPPDATA 'bwf\bwfd.log'
if (Test-Path -LiteralPath $log) {
    Ok ("Log file {0} exists. Its last 20 lines (lines with setup_token are left out):" -f $log)
    Get-Content -LiteralPath $log -Tail 20 | Where-Object { $_ -notmatch 'setup_token' } | ForEach-Object { Write-Host ("     {0}" -f $_) }
} else {
    Fail ("Log file {0} does not exist." -f $log) 'Start bwf from the Start menu, then run this script again.'
}

# 9. How to remove it.
Info 'To remove bwf: Settings, Apps, Installed apps, bwf, Uninstall. bwf''s settings and state stay in %LOCALAPPDATA%\bwf; delete that folder to remove them too.'

if ($script:failed -gt 0) {
    Write-Host ("{0} check(s) failed." -f $script:failed)
    exit 1
}
Write-Host 'All checks passed.'
exit 0
