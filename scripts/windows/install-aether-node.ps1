# Runs an Aether node, and optionally its miner, in the background on
# Windows: both start at boot, before anyone logs in, and restart within a
# minute if they stop. Run once from PowerShell "as Administrator".
#
#   .\install-aether-node.ps1 -Aetherd C:\aether\aetherd.exe
#   .\install-aether-node.ps1 -Aetherd C:\aether\aetherd.exe `
#       -Powminer C:\aether\powminer.exe -Miner aether1... -From miner `
#       -Threads 4 -PassphraseFile C:\aether-keys\miner-pass.txt
#   .\install-aether-node.ps1 -Uninstall
#
# It registers two scheduled tasks, "Aether Node" and "Aether Miner", each
# running a small script in -InstallDir (run-node.ps1, run-miner.ps1) that
# calls aether-ensure.ps1, copied there too; the logs go there as well. Nothing
# else is changed: the node's home must already exist (aetherd init
# <name> --chain-id aether-1 --home <NodeHome>), and the miner's key must
# already be in the keyring under %USERPROFILE%\.aether.
#
# To upgrade aetherd: stop the node (Stop-ScheduledTask "Aether Node" and
# end aetherd in Task Manager), replace the .exe at the same path, then
# Start-ScheduledTask "Aether Node". Never run a second copy by hand while
# the task runs one.
param(
  [string]$Aetherd = "",
  [string]$NodeHome = "$env:USERPROFILE\.aether",
  [string]$Powminer = "",
  [string]$Miner = "",
  [string]$From = "",
  [int]$Threads = 2,
  [string]$KeyringBackend = "file",
  [string]$PassphraseFile = "",
  [string]$InstallDir = "C:\aether",
  [switch]$Uninstall
)
$ErrorActionPreference = "Stop"
$nodeTask = "Aether Node"
$minerTask = "Aether Miner"

if ($Uninstall) {
  foreach ($t in @($nodeTask, $minerTask)) {
    if (Get-ScheduledTask -TaskName $t -ErrorAction SilentlyContinue) {
      Stop-ScheduledTask -TaskName $t -ErrorAction SilentlyContinue
      Unregister-ScheduledTask -TaskName $t -Confirm:$false
      Write-Host "removed task: $t"
    }
  }
  Write-Host "The node and miner processes keep running until you end them (Task Manager), or until the next reboot."
  exit 0
}

if ($Aetherd -eq "" -or -not (Test-Path $Aetherd)) { throw "-Aetherd must name your aetherd.exe" }
if (-not (Test-Path (Join-Path $NodeHome "config\genesis.json"))) {
  throw "no node at ${NodeHome}: run '$Aetherd init <name> --chain-id aether-1 --home $NodeHome' first"
}
$withMiner = $Powminer -ne ""
if ($withMiner) {
  if (-not (Test-Path $Powminer)) { throw "-Powminer: no such file $Powminer" }
  if ($Miner -eq "" -or $From -eq "") { throw "-Miner (address) and -From (key name) are needed with -Powminer" }
  if ($KeyringBackend -eq "file" -and ($PassphraseFile -eq "" -or -not (Test-Path $PassphraseFile))) {
    throw "-PassphraseFile must name the file holding the keyring password (a file keyring can't ask at boot)"
  }
}

New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
$ensure = Join-Path $InstallDir "aether-ensure.ps1"
Copy-Item -Force (Join-Path $PSScriptRoot "aether-ensure.ps1") $ensure

# The tasks run as you, whether or not you're logged in, with no stored
# password (S4U): the node needs no network share, only the internet.
$principal = New-ScheduledTaskPrincipal -UserId "$env:USERDOMAIN\$env:USERNAME" -LogonType S4U -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
  -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
$boot = New-ScheduledTaskTrigger -AtStartup
$every = New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(1) `
  -RepetitionInterval (New-TimeSpan -Minutes 1) -RepetitionDuration (New-TimeSpan -Days 9999)

# PowerShell single-quoted literal: no variable or escape is expanded.
function Q($s) { "'" + $s.Replace("'", "''") + "'" }

# Each task runs a small script with its values written in, so no path
# (C:\Users\First Last\.aether) goes through the task's own quoting.
function Register-Ensure($name, $script, $exe, $arguments, $match, $log, $pass) {
  $body = "& " + (Q $ensure) + " -Exe " + (Q $exe) + " -Arguments " + (Q $arguments) + " -Match " + (Q $match) + " -Log " + (Q $log)
  if ($pass -ne "") { $body += " -PassphraseFile " + (Q $pass) }
  $body += "`r`nexit `$LASTEXITCODE`r`n"
  $path = Join-Path $InstallDir $script
  Set-Content -Path $path -Value $body -Encoding UTF8
  $action = New-ScheduledTaskAction -Execute "powershell.exe" -Argument "-NoProfile -ExecutionPolicy Bypass -File `"$path`""
  if (Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue) {
    Unregister-ScheduledTask -TaskName $name -Confirm:$false
  }
  Register-ScheduledTask -TaskName $name -Action $action -Trigger $boot, $every -Principal $principal -Settings $settings | Out-Null
  Write-Host "registered task: $name ($path, log $log)"
}

# The node: matched by its home folder, so a second copy is never started.
Register-Ensure $nodeTask "run-node.ps1" $Aetherd "start --home `"$NodeHome`"" $NodeHome (Join-Path $InstallDir "node.log") ""

# The miner: matched by its address. No fee: a lone native proof needs
# none, and its reward goes to -Miner.
if ($withMiner) {
  $minerArgs = "--miner $Miner --from $From --keyring-backend $KeyringBackend --auto-submit --loop --threads $Threads --fees 0uaeth"
  Register-Ensure $minerTask "run-miner.ps1" $Powminer $minerArgs $Miner (Join-Path $InstallDir "miner.log") $PassphraseFile
}

Start-ScheduledTask -TaskName $nodeTask
if ($withMiner) { Start-ScheduledTask -TaskName $minerTask }
Write-Host ""
Write-Host "Started. Check the node with:  & '$Aetherd' status --home '$NodeHome'"
Write-Host "Logs are in $InstallDir. Remove both tasks with: .\install-aether-node.ps1 -Uninstall"
