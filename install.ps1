<#
Installs gojacket.exe machine-wide and adds it to the system PATH.

  irm https://raw.githubusercontent.com/fiscma/gojacket/main/install.ps1 | iex

or, to pass options, download the script and run it from an elevated prompt:

  .\install.ps1 -Version v0.1.0 -InstallDir D:\Tools\gojacket

When piped into iex, options come from the environment instead:
GOJACKET_VERSION and GOJACKET_INSTALL_DIR.

Works on Windows PowerShell 5.1 and PowerShell 7. Needs administrator rights.
#>
param(
    [string]$Version = "",
    [string]$InstallDir = ""
)

$script:GojacketRepo = "fiscma/gojacket"
$script:EnvKey = "HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment"

# "AMD64" / "ARM64" (as in PROCESSOR_ARCHITECTURE) -> release archive arch.
# PROCESSOR_ARCHITEW6432 wins: it holds the real architecture when a 32-bit
# PowerShell runs on 64-bit Windows.
function Get-GojacketArch([string]$Native, [string]$Wow) {
    $value = if ($Wow) { $Wow } else { $Native }
    switch ($value) {
        "AMD64" { return "amd64" }
        "ARM64" { return "arm64" }
        default { throw "Unsupported processor architecture '$value'. gojacket is built for amd64 and arm64." }
    }
}

function ConvertTo-GojacketPathKey([string]$Entry) {
    $e = [Environment]::ExpandEnvironmentVariables($Entry.Trim())
    if ($e.Length -gt 3) { $e = $e.TrimEnd('\') }
    $e.ToLowerInvariant()
}

# Returns $Raw with $Dir appended, or $null when $Dir is already listed.
# Existing entries are kept byte for byte (including %VARS% and empty parts).
function Merge-GojacketPath([string]$Raw, [string]$Dir) {
    $key = ConvertTo-GojacketPathKey $Dir
    foreach ($entry in $Raw.Split(';')) {
        if ($entry.Trim() -ne "" -and (ConvertTo-GojacketPathKey $entry) -eq $key) { return $null }
    }
    if ($Raw -eq "") { return $Dir }
    if ($Raw.EndsWith(';')) { return "$Raw$Dir" }
    "$Raw;$Dir"
}

function Test-GojacketAdmin {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    (New-Object Security.Principal.WindowsPrincipal $id).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Send-GojacketEnvChange {
    try {
        Add-Type -Namespace Gojacket -Name Native -MemberDefinition @'
[DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Auto)]
public static extern IntPtr SendMessageTimeout(IntPtr hWnd, uint Msg, UIntPtr wParam, string lParam, uint flags, uint timeout, out UIntPtr result);
'@ -ErrorAction Stop
        $r = [UIntPtr]::Zero
        [void][Gojacket.Native]::SendMessageTimeout([IntPtr]0xffff, 0x1A, [UIntPtr]::Zero, "Environment", 2, 5000, [ref]$r)
    }
    catch { }
}

function Add-GojacketToMachinePath([string]$Dir) {
    $item = Get-Item -Path $script:EnvKey
    $raw = [string]$item.GetValue("Path", "", "DoNotExpandEnvironmentNames")
    $merged = Merge-GojacketPath $raw $Dir
    if ($null -eq $merged) {
        Write-Host "$Dir is already on the system PATH."
    }
    else {
        Set-ItemProperty -Path $script:EnvKey -Name Path -Value $merged -Type ExpandString
        Send-GojacketEnvChange
        Write-Host "Added $Dir to the system PATH."
    }
    if ($null -ne (Merge-GojacketPath $env:Path $Dir)) { $env:Path = "$($env:Path.TrimEnd(';'));$Dir" }
}

function Get-GojacketExpectedHash([string]$ChecksumFile, [string]$Name) {
    foreach ($line in Get-Content -Path $ChecksumFile) {
        if ($line -match '^\s*([0-9a-fA-F]{64})\s+\*?(.+?)\s*$' -and $Matches[2] -eq $Name) { return $Matches[1].ToLowerInvariant() }
    }
    throw "No checksum for $Name in checksums.txt."
}

function Remove-GojacketStale([string]$Dir) {
    Get-ChildItem -Path $Dir -Filter "gojacket.old*.exe" -File -ErrorAction SilentlyContinue | ForEach-Object {
        try { Remove-Item -LiteralPath $_.FullName -Force -ErrorAction Stop } catch { }
    }
}

function Install-Gojacket([string]$Version, [string]$InstallDir) {
    if (-not $Version) { $Version = $env:GOJACKET_VERSION }
    $customDir = [bool]($InstallDir -or $env:GOJACKET_INSTALL_DIR)
    if (-not $InstallDir) { $InstallDir = $env:GOJACKET_INSTALL_DIR }
    if (-not $InstallDir) { $InstallDir = Join-Path $env:ProgramFiles "gojacket" }

    if (-not (Test-GojacketAdmin)) {
        throw ("The installer needs administrator rights. Open PowerShell with 'Run as administrator' and run it again:`n" +
            "  irm https://raw.githubusercontent.com/$script:GojacketRepo/main/install.ps1 | iex")
    }

    if ($PSVersionTable.PSVersion.Major -lt 6) {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    }
    $ProgressPreference = "SilentlyContinue"
    $headers = @{ "User-Agent" = "gojacket-install" }

    $arch = Get-GojacketArch $env:PROCESSOR_ARCHITECTURE $env:PROCESSOR_ARCHITEW6432

    if (-not $Version) {
        Write-Host "Looking up the latest release..."
        $Version = (Invoke-RestMethod -Uri "https://api.github.com/repos/$script:GojacketRepo/releases/latest" -Headers $headers).tag_name
        if (-not $Version) { throw "Could not determine the latest release." }
    }
    $tag = if ($Version.StartsWith("v")) { $Version } else { "v$Version" }
    $plain = $tag.Substring(1)
    $zipName = "gojacket_${plain}_windows_${arch}.zip"
    $base = "https://github.com/$script:GojacketRepo/releases/download/$tag"

    $tmp = Join-Path $env:TEMP ("gojacket-install-" + [Guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        Write-Host "Downloading gojacket $tag ($arch)..."
        $zip = Join-Path $tmp $zipName
        $sums = Join-Path $tmp "checksums.txt"
        Invoke-WebRequest -Uri "$base/$zipName" -OutFile $zip -Headers $headers -UseBasicParsing
        Invoke-WebRequest -Uri "$base/checksums.txt" -OutFile $sums -Headers $headers -UseBasicParsing

        $expected = Get-GojacketExpectedHash $sums $zipName
        $actual = (Get-FileHash -Path $zip -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actual -ne $expected) {
            throw "Checksum mismatch for $zipName (expected $expected, got $actual). Nothing was installed."
        }
        Write-Host "SHA-256 verified."

        $unpacked = Join-Path $tmp "unpacked"
        Expand-Archive -Path $zip -DestinationPath $unpacked -Force
        $newExe = Join-Path $unpacked "gojacket.exe"
        if (-not (Test-Path -LiteralPath $newExe)) { throw "gojacket.exe is missing from $zipName." }

        if (-not (Test-Path -LiteralPath $InstallDir)) { New-Item -ItemType Directory -Path $InstallDir | Out-Null }
        $target = Join-Path $InstallDir "gojacket.exe"
        Remove-GojacketStale $InstallDir

        $moved = $null
        if (Test-Path -LiteralPath $target) {
            # A running exe can be renamed but not overwritten or deleted.
            $old = Join-Path $InstallDir "gojacket.old.exe"
            if (Test-Path -LiteralPath $old) {
                try { Remove-Item -LiteralPath $old -Force -ErrorAction Stop }
                catch { $old = Join-Path $InstallDir ("gojacket.old." + (Get-Date -Format "yyyyMMddHHmmss") + ".exe") }
            }
            Move-Item -LiteralPath $target -Destination $old -Force
            $moved = $old
        }
        try { Copy-Item -LiteralPath $newExe -Destination $target -Force }
        catch {
            if ($moved) { try { Move-Item -LiteralPath $moved -Destination $target -Force } catch { } }
            throw
        }
        if ($moved) {
            try {
                Remove-Item -LiteralPath $moved -Force -ErrorAction Stop
            }
            catch {
                Write-Host "The previous gojacket.exe is in use and was kept as $(Split-Path $moved -Leaf)."
                Write-Host "Running services keep using the old version until they are restarted."
                Write-Host "It is deleted on the next run of this installer once it is no longer in use."
            }
        }
    }
    finally {
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }

    if ($customDir) {
        $pf = @($env:ProgramFiles, $env:ProgramW6432, ${env:ProgramFiles(x86)}) | Where-Object { $_ }
        $full = [IO.Path]::GetFullPath($InstallDir).TrimEnd('\') + '\'
        $underPf = $false
        foreach ($p in $pf) { if ($full.StartsWith($p.TrimEnd('\') + '\', [StringComparison]::OrdinalIgnoreCase)) { $underPf = $true } }
        if (-not $underPf) {
            Write-Warning "$InstallDir is outside Program Files. Services usually run as LocalSystem, so only administrators should be able to write there. The installer did not change its permissions."
        }
    }

    Add-GojacketToMachinePath $InstallDir

    Write-Host ""
    & $target version
    Write-Host "Installed to $target"
}

if ($env:GOJACKET_INSTALL_LIB -ne "1") {
    try {
        Install-Gojacket $Version $InstallDir
    }
    catch {
        Write-Host "gojacket install failed: $($_.Exception.Message)" -ForegroundColor Red
        # A script file gets a real exit code; under iex, exit would close the user's shell.
        if ($MyInvocation.MyCommand.Path) { exit 1 }
    }
}
