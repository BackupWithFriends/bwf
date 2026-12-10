# test/winsvc/windows-service.ps1: the CI job windows-service (contracts
# §35.10). On a GitHub windows-latest runner (an elevated administrator),
# it installs the system MSI, checks the bwfd service, bwf as the
# runner's administrator and as a new standard account, the firewall
# rule, a stop, and the uninstall. Not for a person's computer: it makes
# a local account and installs and removes bwf for all users.
#
#   pwsh test/winsvc/windows-service.ps1 -Msi PATH -Runas PATH -Logs DIR
#
# Runas is test/winsvc/runas built for Windows. The MSI's logs, bwfd's
# log and each command's output go to Logs. Exit status 1 when a check
# failed (all checks run; the first ones that cannot go on stop it).
param(
  [Parameter(Mandatory)] [string] $Msi,
  [Parameter(Mandatory)] [string] $Runas,
  [Parameter(Mandatory)] [string] $Logs
)
$ErrorActionPreference = 'Stop'
New-Item -ItemType Directory -Force $Logs | Out-Null
$script:failed = @()
function Fail([string] $m) { Write-Host "FAIL: $m"; $script:failed += $m }
function Pass([string] $m) { Write-Host "ok: $m" }

# Run a program with its argument string passed as it is (netsh and
# msiexec read their own quotes); returns the exit code, output in $file.
function Exec([string] $exe, [string] $argString, [string] $file) {
  $p = Start-Process -FilePath $exe -ArgumentList $argString -Wait -PassThru -NoNewWindow `
    -RedirectStandardOutput $file -RedirectStandardError "$file.err"
  Get-Content $file, "$file.err" -ErrorAction SilentlyContinue | Write-Host
  return $p.ExitCode
}

$programs = Join-Path $env:ProgramFiles 'bwf'
$bwf = Join-Path $programs 'bwf.exe'
$data = Join-Path $env:ProgramData 'bwf'
$rule = 'name="bwf (bwfd)"'

# 1. Install.
$code = Exec 'msiexec.exe' "/i `"$Msi`" /qn /l*v `"$Logs\msi-install.log`"" "$Logs\msiexec-i.txt"
if ($code -ne 0 -and $code -ne 3010) { Fail "msiexec /i exited $code"; exit 1 }
Pass "installed (msiexec $code)"

# 2. The service: running, automatic, LocalSystem, with --service.
$svc = $null
for ($i = 0; $i -lt 30; $i++) {
  $svc = Get-CimInstance Win32_Service -Filter "Name='bwfd'"
  if ($svc -and $svc.State -eq 'Running') { break }
  Start-Sleep -Seconds 1
}
if (-not $svc) { Fail 'no service bwfd'; exit 1 }
Write-Host "service: $($svc.State), $($svc.StartMode), $($svc.StartName), $($svc.PathName)"
if ($svc.State -ne 'Running') { Fail "service state $($svc.State)" } else { Pass 'service running' }
if ($svc.StartName -ne 'LocalSystem') { Fail "service account $($svc.StartName)" } else { Pass 'LocalSystem' }
if ($svc.StartMode -ne 'Auto') { Fail "start mode $($svc.StartMode)" }
if ($svc.PathName -notmatch '--service') { Fail "command line $($svc.PathName)" }
sc.exe qfailure bwfd | Write-Host

# The tray at login for every account, and PATH.
$run = (Get-ItemProperty 'HKLM:\Software\Microsoft\Windows\CurrentVersion\Run' -ErrorAction SilentlyContinue).'bwf-tray'
Write-Host "Run value: $run"
if ($run -notmatch '--socket' -or $run -match '--start-bwfd') { Fail "Run value $run" }
if ([Environment]::GetEnvironmentVariable('Path', 'Machine') -notlike "*$programs*") { Fail 'the system PATH lacks the programs' }

# 3. bwf status as the runner's administrator, by its full path (the
# system socket, found without flags).
$ok = $false
for ($i = 0; $i -lt 30; $i++) {
  & $bwf status *> "$Logs\status-admin.txt"
  if ($LASTEXITCODE -eq 0) { $ok = $true; break }
  Start-Sleep -Seconds 1
}
Get-Content "$Logs\status-admin.txt" | Write-Host
if ($ok) { Pass 'bwf status (administrator)' } else { Fail 'bwf status as the administrator' }

# 4. A standard account: the status, and admin_only for a change.
$user = 'bwfci'
$pw = 'Bw1!' + -join ((1..8) | ForEach-Object { '{0:x}' -f (Get-Random -Maximum 16) })
net user $user /delete 2>$null | Out-Null
net user $user $pw /add | Out-Null
$dir = 'C:\Users\Public\bwfci'
New-Item -ItemType Directory -Force $dir | Out-Null
icacls $dir /grant '*S-1-5-11:(OI)(CI)M' | Out-Null
$out = & $Runas -user $user -password $pw -dir $dir $bwf status 2>&1
$code = $LASTEXITCODE
$out | Out-File "$Logs\status-standard.txt"
$out | Write-Host
if ($code -eq 0 -and ($out -join "`n") -match 'This server:') { Pass 'bwf status (standard account)' } else { Fail "bwf status as a standard account: exit $code" }
$out = & $Runas -user $user -password $pw -dir $dir $bwf invite --quota 1G 2>&1
$code = $LASTEXITCODE
$out | Out-File "$Logs\invite-standard.txt"
$out | Write-Host
if ($code -eq 1 -and ($out -join "`n") -match 'Only an administrator of this computer can do this') { Pass 'admin_only for a change (standard account)' } else { Fail "bwf invite as a standard account: exit $code" }
net user $user /delete | Out-Null

# 5. The firewall rule.
$code = Exec 'netsh.exe' "advfirewall firewall show rule $rule verbose" "$Logs\rule-installed.txt"
$text = Get-Content "$Logs\rule-installed.txt" -Raw
if ($code -eq 0 -and $text -match [regex]::Escape("$programs\bwfd.exe") -and $text -match 'UDP') { Pass 'firewall rule' } else { Fail "firewall rule (netsh $code)" }

# 6. sc stop: stopped within 30 s, exit code 0.
$sw = [Diagnostics.Stopwatch]::StartNew()
sc.exe stop bwfd | Write-Host
$stopped = $false
while ($sw.Elapsed.TotalSeconds -lt 30) {
  if ((Get-Service bwfd).Status -eq 'Stopped') { $stopped = $true; break }
  Start-Sleep -Milliseconds 200
}
sc.exe query bwfd | Write-Host
if ($stopped) { Pass "stopped in $([int]$sw.Elapsed.TotalMilliseconds) ms" } else { Fail 'bwfd did not stop within 30 s' }
$svc = Get-CimInstance Win32_Service -Filter "Name='bwfd'"
if ($svc.ExitCode -ne 0 -or $svc.ServiceSpecificExitCode -ne 0) { Fail "exit codes $($svc.ExitCode) $($svc.ServiceSpecificExitCode)" }

# bwfd's log, before the uninstall (it stays; the administrator may read it).
Copy-Item (Join-Path $data 'logs\bwfd.log') $Logs -ErrorAction SilentlyContinue

# 7. Uninstall: the service and the rule go, the data stays.
$code = Exec 'msiexec.exe' "/x `"$Msi`" /qn /l*v `"$Logs\msi-uninstall.log`"" "$Logs\msiexec-x.txt"
if ($code -ne 0 -and $code -ne 3010) { Fail "msiexec /x exited $code" } else { Pass "uninstalled (msiexec $code)" }
if (Get-Service bwfd -ErrorAction SilentlyContinue) { Fail 'the service is still there' } else { Pass 'service removed' }
$code = Exec 'netsh.exe' "advfirewall firewall show rule $rule" "$Logs\rule-removed.txt"
if ($code -eq 0) { Fail 'the firewall rule is still there' } else { Pass 'firewall rule removed' }
if (Test-Path (Join-Path $data 'state.json')) { Pass "$data kept" } else { Fail "$data\state.json is gone" }
if (Test-Path $bwf) { Fail 'bwf.exe is still installed' }

if ($script:failed.Count -gt 0) {
  Write-Host "$($script:failed.Count) check(s) failed:"
  $script:failed | ForEach-Object { Write-Host "  $_" }
  exit 1
}
Write-Host 'all checks passed'
