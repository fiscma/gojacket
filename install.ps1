<#
Installs gojacket.exe machine-wide and adds it to the system PATH.

  irm https://raw.githubusercontent.com/fiscma/gojacket/main/install.ps1 | iex

or, to pass options, download the script and run it from an elevated prompt:

  .\install.ps1 -Version v0.1.0 -InstallDir D:\Tools\gojacket -Sha256 <hash>

When piped into iex there are no parameters; the environment is used instead:
GOJACKET_VERSION, GOJACKET_INSTALL_DIR and GOJACKET_SHA256. The installer
never clears them, so they stay set in that session.

Works on Windows PowerShell 5.1 and PowerShell 7. Needs administrator rights
and FullLanguage mode. The install directory must not be writable by anyone
but SYSTEM, Administrators and TrustedInstaller; the installer creates it with
such an ACL, or refuses to use an existing one that does not have it.
#>
param(
    [string]$Version = "",
    [string]$InstallDir = "",
    [string]$Sha256 = ""
)

$script:GojacketRepo = "fiscma/gojacket"
$script:EnvKey = "HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment"
# SYSTEM, Administrators, TrustedInstaller, CREATOR OWNER (inherit-only only)
$script:TrustedSids = @("S-1-5-18", "S-1-5-32-544", "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464")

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

function Test-GojacketVersion([string]$Value) {
    $Value -match '^v?\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$'
}

# Validates and normalizes the install directory. Runs before anything else
# touches the value.
function Resolve-GojacketInstallDir([string]$Dir) {
    if ($Dir -match '[;"%]') { throw "Install directory must not contain ';', '""' or '%': $Dir" }
    if ($Dir -match '^(\\\\|//)') { throw "UNC and device paths are not supported as install directory: $Dir" }
    if ($Dir -notmatch '^[A-Za-z]:[\\/]') { throw "Install directory must be an absolute path like C:\Tools\gojacket: $Dir" }
    $full = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Dir)
    if (-not [IO.Path]::IsPathRooted($full)) { throw "Install directory must be an absolute path: $Dir" }
    if ($full.Length -gt 3) { $full = $full.TrimEnd('\', '/') }
    $full
}

function ConvertTo-GojacketSid($Identity) {
    if ($Identity -is [Security.Principal.SecurityIdentifier]) { return $Identity.Value }
    $Identity.Translate([Security.Principal.SecurityIdentifier]).Value
}

# SIDs allowed to write the install dir: SYSTEM, Administrators,
# TrustedInstaller, the (already verified) admin running this script, and
# direct members of the local Administrators group. Admins creating folders
# often get an explicit full-control entry for their own account; that is no
# escalation risk. The group is looked up by SID because its name is localized.
function Get-GojacketTrustedSids {
    $sids = @($script:TrustedSids)
    try { $sids += [Security.Principal.WindowsIdentity]::GetCurrent().User.Value } catch { }
    try {
        $name = (New-Object Security.Principal.SecurityIdentifier "S-1-5-32-544").Translate([Security.Principal.NTAccount]).Value.Split('\')[-1]
        $group = [ADSI]"WinNT://./$name,group"
        foreach ($m in @($group.Invoke("Members"))) {
            try {
                $bytes = $m.GetType().InvokeMember("objectSid", "GetProperty", $null, $m, $null)
                $sids += (New-Object Security.Principal.SecurityIdentifier $bytes, 0).Value
            }
            catch { }
        }
    }
    catch { }
    $sids | Select-Object -Unique
}

# Returns a list of problems (empty = directory is only writable by trusted
# SIDs, see Get-GojacketTrustedSids). Compares SIDs, not names.
function Get-GojacketAclProblems([string]$Dir, [string[]]$Trusted = (Get-GojacketTrustedSids)) {
    $problems = @()
    $acl = Get-Acl -LiteralPath $Dir
    # Write data, append, EA/attribute writes, delete child, delete, change
    # permissions, take ownership, generic all/write.
    $dangerous = 0x2 -bor 0x4 -bor 0x10 -bor 0x40 -bor 0x100 -bor 0x10000 -bor 0x40000 -bor 0x80000 -bor 0x10000000 -bor 0x40000000
    try {
        $owner = ConvertTo-GojacketSid $acl.GetOwner([Security.Principal.SecurityIdentifier])
        if ($Trusted -notcontains $owner) { $problems += "owner $owner" }
    }
    catch { $problems += "owner could not be determined" }
    foreach ($rule in $acl.Access) {
        if ($rule.AccessControlType -ne "Allow") { continue }
        if (([int]$rule.FileSystemRights -band $dangerous) -eq 0) { continue }
        try { $sid = ConvertTo-GojacketSid $rule.IdentityReference }
        catch { $problems += "$($rule.IdentityReference) (unresolvable)"; continue }
        if ($Trusted -contains $sid) { continue }
        $inheritOnly = ([int]$rule.PropagationFlags -band 2) -ne 0
        if ($sid -eq "S-1-3-0" -and $inheritOnly) { continue }
        $problems += "$($rule.IdentityReference) ($sid) has $($rule.FileSystemRights)"
    }
    $problems
}

# Replaces the ACL with exactly these entries, inheritance cut: SYSTEM and
# Administrators full control, with -UsersRead also Users read/execute
# (install dir; without it: temp dir). Owner becomes Administrators. Written
# as a whole so no entry for the creating account is left behind.
function Set-GojacketProtectedAcl([string]$Dir, [switch]$UsersRead) {
    $sec = New-Object Security.AccessControl.DirectorySecurity
    $sec.SetAccessRuleProtection($true, $false)
    $inherit = [Security.AccessControl.InheritanceFlags]"ContainerInherit, ObjectInherit"
    $prop = [Security.AccessControl.PropagationFlags]::None
    $allow = [Security.AccessControl.AccessControlType]::Allow
    $grants = @(
        @("S-1-5-18", [Security.AccessControl.FileSystemRights]::FullControl),
        @("S-1-5-32-544", [Security.AccessControl.FileSystemRights]::FullControl)
    )
    if ($UsersRead) { $grants += ,@("S-1-5-32-545", [Security.AccessControl.FileSystemRights]::ReadAndExecute) }
    foreach ($g in $grants) {
        $sid = New-Object Security.Principal.SecurityIdentifier $g[0]
        $sec.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule $sid, $g[1], $inherit, $prop, $allow))
    }
    $sec.SetOwner((New-Object Security.Principal.SecurityIdentifier "S-1-5-32-544"))
    try { Set-Acl -LiteralPath $Dir -AclObject $sec -ErrorAction Stop }
    catch { throw "Could not set permissions on ${Dir}: $($_.Exception.Message)" }
}

function Send-GojacketEnvChange {
    try {
        if (-not ('Gojacket.Native' -as [type])) {
            Add-Type -Namespace Gojacket -Name Native -MemberDefinition @'
[DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Auto)]
public static extern IntPtr SendMessageTimeout(IntPtr hWnd, uint Msg, UIntPtr wParam, string lParam, uint flags, uint timeout, out UIntPtr result);
'@ -ErrorAction Stop
        }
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
        if ($merged.Length -gt 32767) { throw "The system PATH would exceed 32767 characters. Shorten it and run the installer again." }
        if ($merged.Length -gt 2048) { Write-Warning "The system PATH is now $($merged.Length) characters long. Some older programs only handle 2048." }
        Set-ItemProperty -Path $script:EnvKey -Name Path -Value $merged -Type ExpandString
        Send-GojacketEnvChange
        Write-Host "Added $Dir to the system PATH."
    }
    if ($null -ne (Merge-GojacketPath $env:Path $Dir)) { $env:Path = "$($env:Path.TrimEnd(';'));$Dir" }
}

function Get-GojacketExpectedHash([string]$ChecksumFile, [string]$Name) {
    foreach ($line in Get-Content -LiteralPath $ChecksumFile) {
        if ($line -match '^\s*([0-9a-fA-F]{64})\s+\*?(.+?)\s*$' -and $Matches[2] -eq $Name) { return $Matches[1].ToLowerInvariant() }
    }
    throw "No checksum for $Name in checksums.txt."
}

# "https://github.com/o/r/releases/tag/v1.2.3" -> "v1.2.3", else $null.
function Get-GojacketTagFromLocation([string]$Location) {
    if ($Location -match '/releases/tag/([^/?#]+)$') { return $Matches[1] }
    $null
}

function Invoke-GojacketDownload([string]$Url, [string]$OutFile) {
    try { Invoke-WebRequest -Uri $Url -OutFile $OutFile -Headers @{ "User-Agent" = "gojacket-install" } -UseBasicParsing }
    catch { throw "Download of $Url failed: $($_.Exception.Message)" }
}

# Latest non-prerelease tag. First the redirect of /releases/latest (no API
# rate limit), then the API.
function Get-GojacketLatestTag {
    $headers = @{ "User-Agent" = "gojacket-install" }
    $url = "https://github.com/$script:GojacketRepo/releases/latest"
    $location = $null
    try {
        $r = Invoke-WebRequest -Uri $url -Headers $headers -MaximumRedirection 0 -UseBasicParsing -ErrorAction Stop
        if ($r.Headers -and $r.Headers["Location"]) { $location = [string]($r.Headers["Location"] | Select-Object -First 1) }
    }
    catch {
        # 5.1: WebException; 7: HttpResponseException. Both carry the 302 response.
        $resp = $_.Exception.Response
        if ($resp -and $resp.Headers) {
            if ($resp.Headers -is [Net.WebHeaderCollection]) { $location = $resp.Headers["Location"] }
            elseif ($resp.Headers.Location) { $location = [string]$resp.Headers.Location }
        }
    }
    $tag = Get-GojacketTagFromLocation $location
    if (-not $tag) {
        try {
            $tag = (Invoke-RestMethod -Uri "https://api.github.com/repos/$script:GojacketRepo/releases/latest" -Headers $headers).tag_name
        }
        catch { throw "Could not determine the latest release from $url or the GitHub API: $($_.Exception.Message)" }
    }
    if (-not $tag) { throw "Could not determine the latest release." }
    $tag
}

function Remove-GojacketStale([string]$Dir) {
    Get-ChildItem -LiteralPath $Dir -Filter "gojacket.old*.exe" -File -ErrorAction SilentlyContinue | ForEach-Object {
        try { Remove-Item -LiteralPath $_.FullName -Force -ErrorAction Stop } catch { }
    }
}

function Install-Gojacket([string]$Version, [string]$InstallDir, [string]$Sha256) {
    $ErrorActionPreference = "Stop"
    if ($PSVersionTable.PSVersion -lt [version]"5.1") { throw "PowerShell 5.1 or newer is required." }
    if ($ExecutionContext.SessionState.LanguageMode -ne "FullLanguage") {
        throw "PowerShell is in $($ExecutionContext.SessionState.LanguageMode) mode. The installer needs FullLanguage mode."
    }
    if (-not $Version) { $Version = $env:GOJACKET_VERSION }
    if (-not $InstallDir) { $InstallDir = $env:GOJACKET_INSTALL_DIR }
    if (-not $Sha256) { $Sha256 = $env:GOJACKET_SHA256 }

    if ($InstallDir) { $InstallDir = Resolve-GojacketInstallDir $InstallDir }
    else {
        $pf = if ($env:ProgramW6432) { $env:ProgramW6432 } else { $env:ProgramFiles }
        $InstallDir = Resolve-GojacketInstallDir (Join-Path $pf "gojacket")
    }
    if ($Version -and -not (Test-GojacketVersion $Version)) { throw "Invalid version '$Version'. Expected something like v0.1.0." }
    if ($Sha256 -and $Sha256 -notmatch '^[0-9a-fA-F]{64}$') { throw "-Sha256 must be 64 hex characters." }

    if (-not (Test-GojacketAdmin)) {
        throw ("The installer needs administrator rights. Open PowerShell with 'Run as administrator' and run it again:`n" +
            "  irm https://raw.githubusercontent.com/$script:GojacketRepo/main/install.ps1 | iex")
    }

    if ($PSVersionTable.PSVersion.Major -lt 6) {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    }
    try {
        $proxy = [Net.WebRequest]::DefaultWebProxy
        if ($proxy) { $proxy.Credentials = [Net.CredentialCache]::DefaultCredentials }
    }
    catch { }
    $ProgressPreference = "SilentlyContinue"

    $arch = Get-GojacketArch $env:PROCESSOR_ARCHITECTURE $env:PROCESSOR_ARCHITEW6432

    if (-not $Version) {
        Write-Host "Looking up the latest release..."
        $Version = Get-GojacketLatestTag
        if (-not (Test-GojacketVersion $Version)) { throw "Unexpected release tag '$Version'." }
    }
    $tag = if ($Version.StartsWith("v")) { $Version } else { "v$Version" }
    $plain = $tag.Substring(1)
    $zipName = "gojacket_${plain}_windows_${arch}.zip"
    $base = "https://github.com/$script:GojacketRepo/releases/download/$tag"

    # Directory check comes before anything is downloaded or copied.
    $createdDir = $false
    if (Test-Path -LiteralPath $InstallDir) {
        if (-not (Test-Path -LiteralPath $InstallDir -PathType Container)) { throw "$InstallDir exists and is not a directory." }
        $problems = @(Get-GojacketAclProblems $InstallDir)
        if ($problems.Count -gt 0) {
            throw ("Refusing to install into ${InstallDir}: it is writable by principals other than SYSTEM, Administrators and TrustedInstaller:`n  " +
                ($problems -join "`n  ") + "`nFix the permissions or choose another -InstallDir.")
        }
    }
    else {
        New-Item -ItemType Directory -Path $InstallDir | Out-Null
        $createdDir = $true
        try {
            Set-GojacketProtectedAcl $InstallDir -UsersRead
            $problems = @(Get-GojacketAclProblems $InstallDir)
            if ($problems.Count -gt 0) { throw "Could not protect ${InstallDir}: $($problems -join '; ')" }
        }
        catch {
            Remove-Item -LiteralPath $InstallDir -Recurse -Force -ErrorAction SilentlyContinue
            throw
        }
    }

    $tmp = Join-Path $env:TEMP ("gojacket-install-" + [Guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    $newPath = Join-Path $InstallDir "gojacket.new.exe"
    $target = Join-Path $InstallDir "gojacket.exe"
    try {
        Set-GojacketProtectedAcl $tmp

        Write-Host "Downloading gojacket $tag ($arch)..."
        $zip = Join-Path $tmp $zipName
        Invoke-GojacketDownload "$base/$zipName" $zip

        if ($Sha256) {
            $expected = $Sha256.ToLowerInvariant()
        }
        else {
            $sums = Join-Path $tmp "checksums.txt"
            Invoke-GojacketDownload "$base/checksums.txt" $sums
            $expected = Get-GojacketExpectedHash $sums $zipName
        }
        $actual = (Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actual -ne $expected) {
            throw "Checksum mismatch for $zipName (expected $expected, got $actual). Nothing was installed."
        }
        Write-Host "SHA-256 verified."

        $unpacked = Join-Path $tmp "unpacked"
        Expand-Archive -LiteralPath $zip -DestinationPath $unpacked -Force
        $extracted = Join-Path $unpacked "gojacket.exe"
        if (-not (Test-Path -LiteralPath $extracted)) { throw "gojacket.exe is missing from $zipName." }

        Remove-GojacketStale $InstallDir
        Remove-Item -LiteralPath $newPath -Force -ErrorAction SilentlyContinue
        Copy-Item -LiteralPath $extracted -Destination $newPath -Force

        # Short window: rename current away, rename new into place.
        # A running exe can be renamed but not overwritten or deleted.
        $moved = $null
        if (Test-Path -LiteralPath $target) {
            $old = Join-Path $InstallDir "gojacket.old.exe"
            if (Test-Path -LiteralPath $old) {
                try { Remove-Item -LiteralPath $old -Force -ErrorAction Stop }
                catch { $old = Join-Path $InstallDir ("gojacket.old." + (Get-Date -Format "yyyyMMddHHmmss") + ".exe") }
            }
            Move-Item -LiteralPath $target -Destination $old -Force
            $moved = $old
        }
        try { Move-Item -LiteralPath $newPath -Destination $target -Force }
        catch {
            if ($moved) { try { Move-Item -LiteralPath $moved -Destination $target -Force } catch { } }
            throw
        }
        if ($moved) {
            try { Remove-Item -LiteralPath $moved -Force -ErrorAction Stop }
            catch {
                Write-Host "The previous gojacket.exe is in use and was kept as $(Split-Path $moved -Leaf)."
                Write-Host "Running services keep using the old version until they are restarted."
                Write-Host "It is deleted on the next run of this installer once it is no longer in use."
            }
        }
    }
    catch {
        Remove-Item -LiteralPath $newPath -Force -ErrorAction SilentlyContinue
        if ($createdDir -and -not (Test-Path -LiteralPath $target)) {
            Remove-Item -LiteralPath $InstallDir -Recurse -Force -ErrorAction SilentlyContinue
        }
        throw
    }
    finally {
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }

    Add-GojacketToMachinePath $InstallDir

    Write-Host ""
    $ErrorActionPreference = "Continue"
    $out = & $target version 2>&1 | ForEach-Object { "$_" }
    $code = $LASTEXITCODE
    $ErrorActionPreference = "Stop"
    if ($code -ne 0) { throw "Installed $target but 'gojacket version' failed (exit $code): $(@($out) -join ' ')" }
    Write-Host ($out -join "`n")
    Write-Host "Installed to $target"
    Write-Host "Shells that are already open need a restart to see the new PATH."
}

if ($env:GOJACKET_INSTALL_LIB -ne "1") {
    try {
        Install-Gojacket $Version $InstallDir $Sha256
    }
    catch {
        # A script file gets an exit code. Under iex, exit would close the
        # user's shell, so rethrow and let the caller see a failure.
        if ($MyInvocation.MyCommand.Path) {
            Write-Host "gojacket install failed: $($_.Exception.Message)" -ForegroundColor Red
            exit 1
        }
        throw
    }
}
