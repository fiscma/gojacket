#Requires -RunAsAdministrator
<#
Runs the shutdown prototype as a real Windows service and checks:
  1. Stop-Service runs the JVM's shutdown hooks.
  2. A JVM crash is reported as a service failure and SCM restarts it.
  3. Killing the wrapper doesn't leave an orphaned java.exe.

Expects proto.exe and hook.jar next to this script. Only a Java runtime is
needed; pass -Java if java.exe isn't on PATH.
#>
param(
    [string]$Java = "",
    [string]$Dir = "C:\gojacket-proto",
    [string]$Name = "gojacket-proto"
)

$ErrorActionPreference = "Stop"
$failed = 0

function Check([string]$what, [bool]$ok) {
    if ($ok) { Write-Host "PASS  $what" -ForegroundColor Green }
    else { Write-Host "FAIL  $what" -ForegroundColor Red; $script:failed++ }
}

function Marker { if (Test-Path "$Dir\hook.txt") { @(Get-Content "$Dir\hook.txt") } else { @() } }

function LastJavaPid {
    $line = Marker | Where-Object { $_ -match "started pid (\d+)" } | Select-Object -Last 1
    if ($line -match "started pid (\d+)") { [int]$Matches[1] }
}

function WaitFor([scriptblock]$cond, [int]$seconds) {
    $end = (Get-Date).AddSeconds($seconds)
    while ((Get-Date) -lt $end) { if (& $cond) { return $true }; Start-Sleep -Milliseconds 500 }
    return $false
}

# --- setup ---------------------------------------------------------------
$java = if ($Java) { (Resolve-Path $Java).Path } else { (Get-Command java -ErrorAction Stop).Source }
Write-Host "java: $java"
New-Item -ItemType Directory -Force $Dir | Out-Null
Copy-Item "$PSScriptRoot\proto.exe", "$PSScriptRoot\hook.jar" $Dir -Force

if (Get-Service $Name -ErrorAction SilentlyContinue) {
    Stop-Service $Name -ErrorAction SilentlyContinue
    sc.exe delete $Name | Out-Null
    Start-Sleep 2
}
$bin = "`"$Dir\proto.exe`" -java `"$java`" -jar `"$Dir\hook.jar`" -timeout 30s"
sc.exe create $Name binPath= $bin start= demand | Out-Null
sc.exe failure $Name reset= 0 actions= restart/3000 | Out-Null
sc.exe failureflag $Name 1 | Out-Null
Remove-Item "$Dir\hook.txt", "$Dir\proto.log", "$Dir\jvm.out.log", "$Dir\crash" -ErrorAction SilentlyContinue

try {
    # --- 1. graceful stop ------------------------------------------------
    Write-Host "`n1. graceful stop"
    Start-Service $Name
    Check "JVM started" (WaitFor { LastJavaPid } 15)
    Stop-Service $Name
    $m = @(Marker)
    Check "shutdown hook started" ($m -match "hook started").Count
    Check "shutdown hook finished" ($m -match "hook finished").Count
    Check "hook.txt written in $Dir (working dir)" (Test-Path "$Dir\hook.txt")
    Check "service stopped" ((Get-Service $Name).Status -eq "Stopped")

    # --- 2. crash -> SCM restart -----------------------------------------
    Write-Host "`n2. crash propagation"
    Remove-Item "$Dir\hook.txt"
    Start-Service $Name
    Check "JVM started" (WaitFor { LastJavaPid } 15)
    $first = LastJavaPid
    New-Item "$Dir\crash" | Out-Null
    Check "JVM crashed" (WaitFor { (@(Marker) -match "crashing").Count } 10)
    Check "SCM restarted the service (new JVM pid)" (WaitFor { $p = LastJavaPid; $p -and $p -ne $first } 20)
    $events = Get-WinEvent -FilterHashtable @{ LogName = "System"; ProviderName = "Service Control Manager"; StartTime = (Get-Date).AddMinutes(-2) } -ErrorAction SilentlyContinue |
        Where-Object { $_.Message -like "*$Name*" -and $_.Id -in 7024, 7031, 7034 }
    Check "SCM logged a failure event (7024/7031/7034)" ($events.Count -gt 0)

    # --- 3. wrapper killed -> no orphan ----------------------------------
    Write-Host "`n3. no orphaned JVM"
    $javaPid = LastJavaPid
    $svcPid = (Get-CimInstance Win32_Service -Filter "Name='$Name'").ProcessId
    Stop-Process -Id $svcPid -Force
    Check "java.exe $javaPid gone after wrapper was killed" (WaitFor { -not (Get-Process -Id $javaPid -ErrorAction SilentlyContinue) } 10)
}
finally {
    # Recovery may have restarted the service after test 3.
    Start-Sleep 4
    Stop-Service $Name -ErrorAction SilentlyContinue
    sc.exe delete $Name | Out-Null
    Write-Host "`nLogs: $Dir\proto.log, $Dir\jvm.out.log, $Dir\hook.txt"
}

if ($failed) { Write-Host "`n$failed check(s) failed" -ForegroundColor Red; exit 1 }
Write-Host "`nall checks passed" -ForegroundColor Green
