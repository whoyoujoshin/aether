# Keeps one Aether program running on Windows: aetherd (the node) or
# powminer (the miner). The scheduled tasks that install-aether-node.ps1
# registers run it (through run-node.ps1 / run-miner.ps1) at boot and
# every minute; it starts the program only if
# no copy of it is already running, and then waits for it to exit, so the
# next run starts it again after a crash.
#
# Never two copies: a validator's node signing in two places is a double
# sign. A copy counts as running when a process of the same program (any
# file name starting with the same word, e.g. aetherd-v1.0.9.exe) has
# -Match in its command line.
param(
  [Parameter(Mandatory = $true)][string]$Exe,
  [Parameter(Mandatory = $true)][string]$Arguments,
  [Parameter(Mandatory = $true)][string]$Match,
  [Parameter(Mandatory = $true)][string]$Log,
  [string]$PassphraseFile = ""
)
$ErrorActionPreference = "Stop"

function Write-Log($msg) {
  $line = "{0} {1}" -f (Get-Date -Format "yyyy-MM-dd HH:mm:ss"), $msg
  Add-Content -Path "$Log.ensure" -Value $line
}

# "aetherd-v1.0.9.exe" -> "aetherd", "powminer.exe" -> "powminer"
$base = ([System.IO.Path]::GetFileNameWithoutExtension($Exe) -split "[-_.]")[0]
$running = @(Get-CimInstance Win32_Process | Where-Object {
  $_.Name -like "$base*.exe" -and $_.CommandLine -and $_.CommandLine.Contains($Match)
})
if ($running.Count -gt 0) {
  exit 0
}

Write-Log "starting: $Exe $Arguments"
# A ProcessStartInfo, not Start-Process: started from a scheduled task,
# Start-Process didn't pass the child the passphrase variable
# (docs/SERVICE-KEYS.md, the Injective relayer on DardenPC).
$psi = New-Object System.Diagnostics.ProcessStartInfo
$psi.FileName = "cmd.exe"
# cmd /c ""exe" args >> "log" 2>&1": cmd drops the outer pair of quotes.
$psi.Arguments = '/c ""' + $Exe + '" ' + $Arguments + ' >> "' + $Log + '" 2>&1"'
$psi.UseShellExecute = $false
$psi.CreateNoWindow = $true
if ($PassphraseFile -ne "") {
  $psi.EnvironmentVariables["AETHER_KEYRING_PASSPHRASE_FILE"] = $PassphraseFile
}
$p = [System.Diagnostics.Process]::Start($psi)
$p.WaitForExit()
Write-Log ("exited code=" + $p.ExitCode)
exit $p.ExitCode
