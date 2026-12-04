#Requires -RunAsAdministrator
<#
Integration test of the gojacket CLI against the real Service Control Manager:
  - install registers the service, recovery actions and event source
  - stop runs the JVM's shutdown hooks
  - restart works, and the previous output log is rotated
  - a JVM crash is reported as a service failure and SCM restarts it
  - killing the wrapper doesn't leave an orphaned java.exe
  - status shows the stored launch configuration
  - uninstall removes the service and the event source

Expects gojacket.exe and hook.jar next to this script. Only a Java runtime is
needed; pass -Java if java.exe isn't on PATH and JAVA_HOME isn't set.
#>
param(
    [string]$Java = "",
    [string]$WorkDir = "C:\gojacket-test",
    [string]$ServiceName = "gojacket-test"
)

$ErrorActionPreference = "Stop"
$failed = 0
$exe = Join-Path $WorkDir "gojacket.exe"
$outLog = Join-Path $WorkDir "$ServiceName.out.log"
$sourceKey = "HKLM:\SYSTEM\CurrentControlSet\Services\EventLog\Application\$ServiceName"

function Check([string]$what, [bool]$ok) {
    if ($ok) { Write-Host "PASS  $what" -ForegroundColor Green }
    else { Write-Host "FAIL  $what" -ForegroundColor Red; $script:failed++ }
}

# Runs gojacket.exe. Native stderr must not abort the script under
# ErrorActionPreference Stop, so relax it here and hand back text and code.
function Gojacket([string[]]$CliArgs) {
    $saved = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    try {
        $text = & $exe @CliArgs 2>&1 | ForEach-Object { "$_" }
        $code = $LASTEXITCODE
    }
    finally { $ErrorActionPreference = $saved }
    [pscustomobject]@{ Code = $code; Text = (@($text) -join "`n") }
}

function ScExe([string[]]$CliArgs) {
    $saved = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    try { $text = & sc.exe @CliArgs 2>&1 | ForEach-Object { "$_" } }
    finally { $ErrorActionPreference = $saved }
    @($text) -join "`n"
}

function Marker {
    $file = Join-Path $WorkDir "hook.txt"
    if (Test-Path $file) { @(Get-Content $file) } else { @() }
}

function LastJavaPid {
    $line = @(Marker | Where-Object { $_ -match "started pid (\d+)" }) | Select-Object -Last 1
    if ($line -match "started pid (\d+)") { [int]$Matches[1] }
}

function WaitFor([scriptblock]$Cond, [int]$Seconds) {
    $end = (Get-Date).AddSeconds($Seconds)
    while ((Get-Date) -lt $end) {
        if (& $Cond) { return $true }
        Start-Sleep -Milliseconds 500
    }
    return $false
}

function ServiceExists { [bool](Get-Service $ServiceName -ErrorAction SilentlyContinue) }

function Cleanup {
    if (ServiceExists) {
        $r = Gojacket @("uninstall", $ServiceName)
        if ($r.Code -ne 0) {
            ScExe @("stop", $ServiceName) | Out-Null
            Start-Sleep 3
            ScExe @("delete", $ServiceName) | Out-Null
        }
    }
    if (Test-Path $sourceKey) { Remove-Item $sourceKey -Force -ErrorAction SilentlyContinue }
}

# --- setup ---------------------------------------------------------------
$JavaPath = if ($Java) { (Resolve-Path $Java).Path } else { (Get-Command java -ErrorAction Stop).Source }
Write-Host "java: $JavaPath"
New-Item -ItemType Directory -Force $WorkDir | Out-Null
Copy-Item (Join-Path $PSScriptRoot "gojacket.exe"), (Join-Path $PSScriptRoot "hook.jar") $WorkDir -Force
Cleanup
Remove-Item (Join-Path $WorkDir "hook.txt"), (Join-Path $WorkDir "crash"), "$outLog*" -ErrorAction SilentlyContinue

try {
    # --- 0. install ------------------------------------------------------
    Write-Host "`n0. install"
    $r = Gojacket @("install", "--name", $ServiceName, "--jar", (Join-Path $WorkDir "hook.jar"),
        "--java", $JavaPath, "--stop-timeout", "30s", "--start", "manual",
        "--description", "gojacket integration test",
        "--jvm-opt", "-Dgojacket.test=hello world", "--", "alpha", "beta gamma")
    Check "install succeeded" ($r.Code -eq 0)
    if ($r.Code -ne 0) { Write-Host $r.Text }
    Check "service registered" (ServiceExists)
    $again = Gojacket @("install", "--name", $ServiceName, "--jar", (Join-Path $WorkDir "hook.jar"), "--java", $JavaPath)
    Check "second install is refused" ($again.Code -ne 0)
    Check "event source registered" (Test-Path $sourceKey)
    $failure = ScExe @("qfailure", $ServiceName)
    Check "recovery action is restart" ($failure -match "RESTART")
    $cim = Get-CimInstance Win32_Service -Filter "Name='$ServiceName'"
    Check "start type is manual" ($cim.StartMode -eq "Manual")
    $st = Gojacket @("status", $ServiceName)
    Check "status exits 0" ($st.Code -eq 0)
    Check "status shows stopped" ($st.Text -match "stopped")
    Check "status shows the jar" ($st.Text.Contains((Join-Path $WorkDir "hook.jar")))
    Check "status shows the app args" ($st.Text.Contains("beta gamma"))
    Check "status shows the jvm opt" ($st.Text.Contains("-Dgojacket.test=hello world"))

    # --- 1. graceful stop ------------------------------------------------
    Write-Host "`n1. graceful stop"
    $r = Gojacket @("start", $ServiceName)
    Check "start succeeded" ($r.Code -eq 0)
    Check "JVM started" (WaitFor { LastJavaPid } 15)
    $m = @(Marker)
    Check "app args arrived" (@($m -match "args alpha beta gamma").Count -gt 0)
    Check "jvm opt arrived" (@($m -match "prop hello world").Count -gt 0)
    $st = Gojacket @("status", $ServiceName)
    Check "status shows running with a pid" (($st.Text -match "running") -and ($st.Text -match "pid:\s+\d+"))
    $r = Gojacket @("stop", $ServiceName)
    Check "stop succeeded" ($r.Code -eq 0)
    $m = @(Marker)
    Check "shutdown hook started" (@($m -match "hook started").Count -gt 0)
    Check "shutdown hook finished" (@($m -match "hook finished").Count -gt 0)
    Check "hook.txt written in $WorkDir (working dir)" (Test-Path (Join-Path $WorkDir "hook.txt"))
    Check "service stopped" ((Get-Service $ServiceName).Status -eq "Stopped")
    Check "JVM output captured in $ServiceName.out.log" ((Test-Path $outLog) -and (@(Get-Content $outLog) -match "running in").Count -gt 0)
    $events = @(Get-WinEvent -FilterHashtable @{ LogName = "Application"; ProviderName = $ServiceName } -ErrorAction SilentlyContinue)
    Check "wrapper wrote to the event log" ($events.Count -gt 0)

    # --- 2. restart ------------------------------------------------------
    Write-Host "`n2. restart"
    Remove-Item (Join-Path $WorkDir "hook.txt")
    Gojacket @("start", $ServiceName) | Out-Null
    Check "JVM started" (WaitFor { LastJavaPid } 15)
    $first = LastJavaPid
    $r = Gojacket @("restart", $ServiceName)
    Check "restart succeeded" ($r.Code -eq 0)
    Check "restart started a new JVM" (WaitFor { $p = LastJavaPid; $p -and $p -ne $first } 15)
    $starts = @(@(Get-Content $outLog) -match "gojacket: JVM starting")
    Check "output log keeps earlier starts (marker per start)" ($starts.Count -ge 2)

    # --- 3. crash -> SCM restart -----------------------------------------
    Write-Host "`n3. crash propagation"
    $first = LastJavaPid
    New-Item (Join-Path $WorkDir "crash") | Out-Null
    Check "JVM crashed" (WaitFor { @(@(Marker) -match "crashing").Count -gt 0 } 10)
    Check "SCM restarted the service (new JVM pid)" (WaitFor { $p = LastJavaPid; $p -and $p -ne $first } 30)
    $since = (Get-Date).AddMinutes(-3)
    $events = @(Get-WinEvent -FilterHashtable @{ LogName = "System"; ProviderName = "Service Control Manager"; StartTime = $since } -ErrorAction SilentlyContinue |
        Where-Object { $_.Message -like "*$ServiceName*" -and $_.Id -in 7024, 7031, 7034 })
    Check "SCM logged a failure event (7024/7031/7034)" ($events.Count -gt 0)

    # --- 4. wrapper killed -> no orphan ----------------------------------
    Write-Host "`n4. no orphaned JVM"
    $javaPid = LastJavaPid
    $wrapperPid = (Get-CimInstance Win32_Service -Filter "Name='$ServiceName'").ProcessId
    Stop-Process -Id $wrapperPid -Force
    Check "java.exe $javaPid gone after wrapper was killed" (WaitFor { -not (Get-Process -Id $javaPid -ErrorAction SilentlyContinue) } 10)

    # --- 5. uninstall ----------------------------------------------------
    Write-Host "`n5. uninstall"
    # Recovery may be restarting the service after test 4.
    Start-Sleep 4
    $r = Gojacket @("uninstall", $ServiceName)
    Check "uninstall succeeded" ($r.Code -eq 0)
    if ($r.Code -ne 0) { Write-Host $r.Text }
    Check "service removed" (WaitFor { -not (ServiceExists) } 10)
    Check "event source removed" (-not (Test-Path $sourceKey))
    $st = Gojacket @("status", $ServiceName)
    Check "status reports not installed" ($st.Code -ne 0)
}
finally {
    Cleanup
    Write-Host "`nLogs: $outLog, $(Join-Path $WorkDir 'hook.txt')"
}

if ($failed) { Write-Host "`n$failed check(s) failed" -ForegroundColor Red; exit 1 }
Write-Host "`nall checks passed" -ForegroundColor Green
