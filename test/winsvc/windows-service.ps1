# test/winsvc/windows-service.ps1: the CI job windows-service (contracts
# §35.10). On a GitHub windows-latest runner (an elevated administrator),
# it installs, upgrades and removes the user MSI, then installs the
# system MSI over an older one and over itself, checks the bwfd service,
# bwf as the runner's administrator and as a new standard account, the
# firewall rule, a stop, a refused downgrade, and the uninstall. Not for
# a person's computer: it makes a local account and installs and removes
# bwf for the runner's account and for all users.
#
#   pwsh test/winsvc/windows-service.ps1 -Msis DIR -Runas PATH -Logs DIR
#
# Msis holds what test/winsvc/msi-variants.sh writes: user.msi,
# user-again.msi (the same version, another ProductCode), user-old.msi
# (0.0.1), and the same three of the system MSI. Runas is
# test/winsvc/runas built for Windows. The MSIs' logs, bwfd's log and
# each command's output go to Logs. Exit status 1 when a check failed
# (all checks run; the first ones that cannot go on stop it).
param(
  [Parameter(Mandatory)] [string] $Msis,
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

# msiexec /i or /x of PACKAGE (a file or a ProductCode), with the
# verbose log $Logs\NAME.log; returns the exit code.
function Msiexec([string] $op, [string] $package, [string] $name) {
  return Exec 'msiexec.exe' "$op `"$package`" /qn /l*v `"$Logs\$name.log`"" "$Logs\$name.txt"
}
function MsiOk([int] $code) { return $code -eq 0 -or $code -eq 3010 }
function MsiLog([string] $name) { return [string](Get-Content "$Logs\$name.log" -Raw -ErrorAction SilentlyContinue) }
# NoTrayStarted LOG: a silent install (/qn) skips the InstallUISequence,
# so BwfStartTray did not run and no tray runs (the MSIs start the tray
# only after an interactive install).
function NoTrayStarted([string] $name) {
  if ((MsiLog $name) -match 'Doing action: BwfStartTray') { Fail "$name ran BwfStartTray in a silent install" }
  elseif (Get-Process bwf-tray -ErrorAction SilentlyContinue) { Fail "a bwf-tray runs after the silent $name" }
  else { Pass "$name started no tray" }
}

# Windows Installer's automation interface, late bound (some of its
# properties take arguments).
$installer = New-Object -ComObject WindowsInstaller.Installer
function Com($obj, [string] $member, [string] $kind, [object[]] $a) {
  # The arguments as plain .NET values: a value from a pipeline is
  # wrapped in a PSObject, which IDispatch rejects (type mismatch).
  $plain = [object[]]@($a | ForEach-Object { if ($_ -is [psobject]) { $_.psobject.BaseObject } else { $_ } })
  return $obj.GetType().InvokeMember($member, [Reflection.BindingFlags]$kind, $null, $obj, $plain)
}
# The ProductCodes installed (for this account or the machine) of an
# UpgradeCode.
function Related([string] $upgradeCode) {
  # (PowerShell enumerates the StringList returned.)
  $out = @(Com $installer 'RelatedProducts' 'GetProperty' @($upgradeCode) | ForEach-Object { [string]$_ })
  return ,$out
}
# A property of an MSI file.
function MsiProperty([string] $path, [string] $prop) {
  $db = Com $installer 'OpenDatabase' 'InvokeMethod' @($path, 0)
  $view = Com $db 'OpenView' 'InvokeMethod' @("SELECT ``Value`` FROM ``Property`` WHERE ``Property`` = '$prop'")
  Com $view 'Execute' 'InvokeMethod' @() | Out-Null
  $rec = Com $view 'Fetch' 'InvokeMethod' @()
  $v = [string](Com $rec 'StringData' 'GetProperty' @(1))
  Com $view 'Close' 'InvokeMethod' @() | Out-Null
  [Runtime.InteropServices.Marshal]::ReleaseComObject($view) | Out-Null
  [Runtime.InteropServices.Marshal]::ReleaseComObject($db) | Out-Null
  return $v
}
# The product of the MSI file is installed, and no other of its
# UpgradeCode.
function ExpectInstalled([string] $msi, [string] $what) {
  $code = MsiProperty $msi 'UpgradeCode'
  $pc = MsiProperty $msi 'ProductCode'
  $ver = MsiProperty $msi 'ProductVersion'
  $got = Related $code
  $vers = @($got | ForEach-Object { [string](Com $installer 'ProductInfo' 'GetProperty' @($_, 'VersionString')) })
  if ($got.Count -eq 1 -and $got[0] -eq $pc -and $vers[0] -eq $ver) { Pass "$what`: $pc $ver installed, alone" }
  else { Fail "$what`: installed $($got -join ' ') ($($vers -join ' ')), want $pc $ver alone" }
}
function ExpectNone([string] $msi, [string] $what) {
  $got = Related (MsiProperty $msi 'UpgradeCode')
  if ($got.Count -eq 0) { Pass "$what`: nothing installed" } else { Fail "$what`: still installed: $($got -join ' ')" }
}
# The log of an upgrade: the older product found (PROPERTY set) and
# removed by RemoveExistingProducts.
function ExpectUpgrade([string] $name, [string] $prop) {
  $log = MsiLog $name
  if ($log -match "Property\(S\): $prop = \{" -and $log -match 'Action start [0-9:]+: RemoveExistingProducts\.') { Pass "$name`: $prop, RemoveExistingProducts" }
  else { Fail "$name`: no $prop or no RemoveExistingProducts in the log" }
}

$userMsi = Join-Path $Msis 'user.msi'
$userAgain = Join-Path $Msis 'user-again.msi'
$userOld = Join-Path $Msis 'user-old.msi'
$Msi = Join-Path $Msis 'system.msi'
$msiAgain = Join-Path $Msis 'system-again.msi'
$msiOld = Join-Path $Msis 'system-old.msi'
$programs = Join-Path $env:ProgramFiles 'bwf'
$bwf = Join-Path $programs 'bwf.exe'
$data = Join-Path $env:ProgramData 'bwf'
$rule = 'name="bwf (bwfd)"'
$userPrograms = Join-Path $env:LOCALAPPDATA 'Programs\bwf'
$marker = 'HKCU:\Software\Backup With Friends\bwf'

# 1. The user MSI (contracts §27.10): 0.0.1, then this version over it
# (an upgrade), then the same version over that (another ProductCode); a
# refused downgrade; the system MSI refused next to it; the uninstall.
$code = Msiexec '/i' $userOld 'user-install-old'
if (MsiOk $code) { Pass "user MSI 0.0.1 installed (msiexec $code)" } else { Fail "user MSI 0.0.1: msiexec /i exited $code" }
ExpectInstalled $userOld 'user MSI 0.0.1'
$code = Msiexec '/i' $userMsi 'user-install'
if (MsiOk $code) { Pass "user MSI installed over 0.0.1 (msiexec $code)" } else { Fail "user MSI over 0.0.1: msiexec /i exited $code" }
ExpectUpgrade 'user-install' 'WIX_UPGRADE_DETECTED'
ExpectInstalled $userMsi 'user MSI upgraded'
$code = Msiexec '/i' $userAgain 'user-install-again'
if (MsiOk $code) { Pass "user MSI of the same version installed over it (msiexec $code)" } else { Fail "user MSI of the same version: msiexec /i exited $code" }
ExpectUpgrade 'user-install-again' 'WIX_SAME_VERSION_UPGRADE_DETECTED'
ExpectInstalled $userAgain 'user MSI same-version upgrade'
NoTrayStarted 'user-install-again'
foreach ($f in 'bwf.exe', 'bwfd.exe', 'bwf-tray.exe', 'restic.exe') {
  if (-not (Test-Path (Join-Path $userPrograms $f))) { Fail "the user MSI did not install $f" }
}
$run = (Get-ItemProperty 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -ErrorAction SilentlyContinue).'bwf-tray'
Write-Host "user Run value: $run"
if ($run -notmatch '--start-bwfd') { Fail "user Run value $run" }
if ([Environment]::GetEnvironmentVariable('Path', 'User') -notlike "*$userPrograms*") { Fail 'the user PATH lacks the programs' }
& (Join-Path $userPrograms 'bwf.exe') version *> "$Logs\user-bwf-version.txt"
if ($LASTEXITCODE -eq 0) { Pass "the user MSI's bwf.exe runs: $(Get-Content "$Logs\user-bwf-version.txt")" } else { Fail "bwf.exe version exited $LASTEXITCODE" }
$code = Msiexec '/i' $userOld 'user-downgrade'
if (-not (MsiOk $code) -and (MsiLog 'user-downgrade') -match 'A newer version of bwf is already installed') { Pass "user MSI downgrade refused (msiexec $code)" }
else { Fail "user MSI downgrade: msiexec /i exited $code" }
ExpectInstalled $userAgain 'user MSI after the refused downgrade'
$code = Msiexec '/i' $Msi 'system-next-to-user'
if (-not (MsiOk $code) -and (MsiLog 'system-next-to-user') -match 'bwf is already installed for this user') { Pass "system MSI refused next to the user install (msiexec $code)" }
else { Fail "system MSI next to the user install: msiexec /i exited $code" }
if (Get-Service bwfd -ErrorAction SilentlyContinue) { Fail 'the refused system MSI left a service' }
$code = Msiexec '/x' (MsiProperty $userAgain 'ProductCode') 'user-uninstall'
if (MsiOk $code) { Pass "user MSI uninstalled (msiexec $code)" } else { Fail "user MSI: msiexec /x exited $code" }
ExpectNone $userAgain 'user MSI uninstalled'
if (Test-Path (Join-Path $userPrograms 'bwf.exe')) { Fail 'the user MSI left bwf.exe' }
if ((Get-ItemProperty $marker -ErrorAction SilentlyContinue).programs) { Fail 'the user MSI left its marker' }
if ([Environment]::GetEnvironmentVariable('Path', 'User') -like "*$userPrograms*") { Fail 'the user MSI left its folder in the user PATH' } else { Pass 'user PATH entry removed' }

# 2. The system MSI: 0.0.1, then this version over it, then the same
# version over that; the checks below are of the last.
$code = Msiexec '/i' $msiOld 'msi-install-old'
if (-not (MsiOk $code)) { Fail "system MSI 0.0.1: msiexec /i exited $code"; exit 1 }
Pass "system MSI 0.0.1 installed (msiexec $code)"
ExpectInstalled $msiOld 'system MSI 0.0.1'
$code = Msiexec '/i' $Msi 'msi-install'
if (-not (MsiOk $code)) { Fail "msiexec /i exited $code"; exit 1 }
Pass "installed over 0.0.1 (msiexec $code)"
ExpectUpgrade 'msi-install' 'WIX_UPGRADE_DETECTED'
ExpectInstalled $Msi 'system MSI upgraded'
$code = Msiexec '/i' $msiAgain 'msi-install-again'
if (-not (MsiOk $code)) { Fail "system MSI of the same version: msiexec /i exited $code"; exit 1 }
Pass "system MSI of the same version installed over it (msiexec $code)"
ExpectUpgrade 'msi-install-again' 'WIX_SAME_VERSION_UPGRADE_DETECTED'
ExpectInstalled $msiAgain 'system MSI same-version upgrade'
NoTrayStarted 'msi-install-again'

# 3. The service: running, automatic, LocalSystem, with --service.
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

# 4. bwf status as the runner's administrator, by its full path (the
# system socket, found without flags).
$ok = $false
for ($i = 0; $i -lt 30; $i++) {
  & $bwf status *> "$Logs\status-admin.txt"
  if ($LASTEXITCODE -eq 0) { $ok = $true; break }
  Start-Sleep -Seconds 1
}
Get-Content "$Logs\status-admin.txt" | Write-Host
if ($ok) { Pass 'bwf status (administrator)' } else { Fail 'bwf status as the administrator' }

# 5. A standard account: the status, and admin_only for a change.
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

# 6. The firewall rule.
$code = Exec 'netsh.exe' "advfirewall firewall show rule $rule verbose" "$Logs\rule-installed.txt"
$text = Get-Content "$Logs\rule-installed.txt" -Raw
if ($code -eq 0 -and $text -match [regex]::Escape("$programs\bwfd.exe") -and $text -match 'UDP') { Pass 'firewall rule' } else { Fail "firewall rule (netsh $code)" }

# 7. sc stop: stopped within 30 s, exit code 0.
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

# A downgrade is refused; the user MSI is refused next to the system
# install.
$code = Msiexec '/i' $msiOld 'msi-downgrade'
if (-not (MsiOk $code) -and (MsiLog 'msi-downgrade') -match 'A newer version of bwf is already installed') { Pass "system MSI downgrade refused (msiexec $code)" }
else { Fail "system MSI downgrade: msiexec /i exited $code" }
ExpectInstalled $msiAgain 'system MSI after the refused downgrade'
$code = Msiexec '/i' $userMsi 'user-next-to-system'
if (-not (MsiOk $code) -and (MsiLog 'user-next-to-system') -match 'bwf is already installed for all users') { Pass "user MSI refused next to the system install (msiexec $code)" }
else { Fail "user MSI next to the system install: msiexec /i exited $code" }

# bwfd's log, before the uninstall (it stays; the administrator may read it).
Copy-Item (Join-Path $data 'logs\bwfd.log') $Logs -ErrorAction SilentlyContinue

# 8. Uninstall: the service and the rule go, the data stays.
$code = Msiexec '/x' (MsiProperty $msiAgain 'ProductCode') 'msi-uninstall'
if ($code -ne 0 -and $code -ne 3010) { Fail "msiexec /x exited $code" } else { Pass "uninstalled (msiexec $code)" }
if (Get-Service bwfd -ErrorAction SilentlyContinue) { Fail 'the service is still there' } else { Pass 'service removed' }
$code = Exec 'netsh.exe' "advfirewall firewall show rule $rule" "$Logs\rule-removed.txt"
if ($code -eq 0) { Fail 'the firewall rule is still there' } else { Pass 'firewall rule removed' }
if (Test-Path (Join-Path $data 'state.json')) { Pass "$data kept" } else { Fail "$data\state.json is gone" }
if (Test-Path $bwf) { Fail 'bwf.exe is still installed' }
if ([Environment]::GetEnvironmentVariable('Path', 'Machine') -like "*$programs*") { Fail 'the system PATH still has the programs' } else { Pass 'system PATH entry removed' }
ExpectNone $msiAgain 'system MSI uninstalled'

if ($script:failed.Count -gt 0) {
  Write-Host "$($script:failed.Count) check(s) failed:"
  $script:failed | ForEach-Object { Write-Host "  $_" }
  exit 1
}
Write-Host 'all checks passed'
