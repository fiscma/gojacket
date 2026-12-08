<#
Tests the helper functions of install.ps1 without installing anything.
Runs on Windows PowerShell 5.1 and PowerShell 7. The ACL checks need Windows
and an elevated prompt; elsewhere they are skipped.
#>
$ErrorActionPreference = "Stop"
$failed = 0
$installer = Join-Path $PSScriptRoot "..\install.ps1"

function Check([string]$what, [bool]$ok) {
    if ($ok) { Write-Host "PASS  $what" }
    else { Write-Host "FAIL  $what" -ForegroundColor Red; $script:failed++ }
}
function Throws([scriptblock]$Block) {
    try { & $Block | Out-Null; $false } catch { $true }
}

$errors = $null
[void][System.Management.Automation.Language.Parser]::ParseFile((Resolve-Path $installer).Path, [ref]$null, [ref]$errors)
Check "install.ps1 parses" ($errors.Count -eq 0)

$env:GOJACKET_INSTALL_LIB = "1"
. $installer
$onWindows = $env:OS -eq "Windows_NT"

# arch
Check "arch AMD64" ((Get-GojacketArch "AMD64" "") -ceq "amd64")
Check "arch ARM64" ((Get-GojacketArch "ARM64" "") -ceq "arm64")
Check "arch WOW64 wins" ((Get-GojacketArch "x86" "ARM64") -ceq "arm64")
Check "arch x86 rejected" (Throws { Get-GojacketArch "x86" "" })

# PATH merge
Check "path: append" ((Merge-GojacketPath 'C:\a;%SystemRoot%\x;' 'C:\b') -ceq 'C:\a;%SystemRoot%\x;C:\b')
Check "path: duplicate (case, trailing slash)" ($null -eq (Merge-GojacketPath 'C:\a;C:\b\' 'C:\B'))
Check "path: empty" ((Merge-GojacketPath '' 'C:\b') -ceq 'C:\b')
Check "path: keeps empty parts" ((Merge-GojacketPath 'C:\a;;C:\c' 'C:\b') -ceq 'C:\a;;C:\c;C:\b')

# checksums.txt
$sums = Join-Path ([IO.Path]::GetTempPath()) ("gojacket-sums-" + [Guid]::NewGuid().ToString("N") + ".txt")
try {
    $a = "a" * 64; $b = "b" * 64
    Set-Content -LiteralPath $sums -Value @("abc  short.zip", "$a  gojacket_0.1.0_windows_amd64.zip", "$($b.ToUpper()) *other.zip")
    Check "hash: found" ((Get-GojacketExpectedHash $sums "gojacket_0.1.0_windows_amd64.zip") -ceq $a)
    Check "hash: binary marker, lowercased" ((Get-GojacketExpectedHash $sums "other.zip") -ceq $b)
    Check "hash: missing entry" (Throws { Get-GojacketExpectedHash $sums "nope.zip" })
}
finally { Remove-Item -LiteralPath $sums -Force -ErrorAction SilentlyContinue }

# release redirect
Check "tag from location" ((Get-GojacketTagFromLocation "https://github.com/fiscma/gojacket/releases/tag/v1.2.3") -ceq "v1.2.3")
Check "tag from releases list" ($null -eq (Get-GojacketTagFromLocation "https://github.com/fiscma/gojacket/releases"))
Check "tag from nothing" ($null -eq (Get-GojacketTagFromLocation $null))

# version
foreach ($v in "v0.1.0", "1.2.3", "v1.0.0-rc.1") { Check "version ok: $v" (Test-GojacketVersion $v) }
foreach ($v in "latest", "v1.2", "v1.2.3;calc", "v1.2.3/../x", "..\v1.2.3", "") { Check "version rejected: '$v'" (-not (Test-GojacketVersion $v)) }

# install dir
foreach ($d in 'C:\a;b', 'C:\a"b', 'C:\%TEMP%\x', '\\server\share\x', '//server/share', '\\?\C:\x', 'relative\dir', 'C:rel', '') {
    Check "install dir rejected: '$d'" (Throws { Resolve-GojacketInstallDir $d })
}
if ($onWindows) {
    Check "install dir normalized" ((Resolve-GojacketInstallDir 'C:\Tools\a\..\gojacket\') -ceq 'C:\Tools\gojacket')
    Check "install dir forward slashes" ((Resolve-GojacketInstallDir 'C:/Tools/gojacket') -ceq 'C:\Tools\gojacket')
}

# ACL check
$principal = $null
if ($onWindows) {
    $principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
}
if ($onWindows -and $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    $base = Join-Path ([IO.Path]::GetTempPath()) ("gojacket-acl-" + [Guid]::NewGuid().ToString("N"))
    $open = Join-Path $base "open"
    $safe = Join-Path $base "safe"
    try {
        New-Item -ItemType Directory -Path $open, $safe -Force | Out-Null

        # Users can modify (also gets the temp dir's inherited ACEs).
        & icacls.exe $open /grant "*S-1-5-32-545:(OI)(CI)M" | Out-Null
        $p = @(Get-GojacketAclProblems $open)
        Check "acl: Users-writable dir refused" ($p.Count -gt 0)
        if ($p.Count -gt 0) { Write-Host "      $($p -join '; ')" }

        Set-GojacketProtectedAcl $safe -UsersRead
        $p = @(Get-GojacketAclProblems $safe)
        Check "acl: protected dir accepted" ($p.Count -eq 0)
        if ($p.Count -gt 0) { Write-Host "      $($p -join '; ')" }

        # Users can only read: still fine. Everyone-write: refused.
        & icacls.exe $safe /grant "*S-1-1-0:(OI)(CI)W" | Out-Null
        Check "acl: Everyone write refused" (@(Get-GojacketAclProblems $safe).Count -gt 0)
    }
    finally { Remove-Item -LiteralPath $base -Recurse -Force -ErrorAction SilentlyContinue }
}
else {
    Write-Host "SKIP  ACL checks need Windows and an elevated prompt"
}

if ($failed) { Write-Host "`n$failed check(s) failed" -ForegroundColor Red; exit 1 }
Write-Host "`nall checks passed"
