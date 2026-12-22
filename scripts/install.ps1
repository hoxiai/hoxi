#Requires -Version 5.1
<#
.SYNOPSIS
  One-line Windows installer for Hoxi Desktop.
.DESCRIPTION
  Downloads the official Hoxi Windows release from GitHub Releases, verifies its
  SHA-256 checksum against the release .sha256 sidecar, installs Hoxi into
  %LOCALAPPDATA%\Programs\Hoxi, creates Desktop and Start Menu shortcuts,
  registers the hoxi:// URL protocol, adds Hoxi to the user PATH, and launches Hoxi.
.EXAMPLE
  irm https://raw.githubusercontent.com/hoxiai/hoxi/main/scripts/install.ps1 | iex
#>
[CmdletBinding()]
param(
  [string]$Version = "",
  [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "Programs\Hoxi"),
  [string]$Mirror = $env:HOXI_INSTALL_MIRROR,
  [string]$Proxy = $env:HOXI_INSTALL_PROXY,
  [string]$App = $env:HOXI_INSTALL_APP,
  [string]$AppTab = $env:HOXI_INSTALL_APP_TAB,
  [switch]$Portable,
  [switch]$NoLaunch
)

$ErrorActionPreference = "Stop"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$PresetApp = ""
if (-not [string]::IsNullOrWhiteSpace($App)) {
  $PresetApp = $App.Trim().ToLowerInvariant()
  if ($PresetApp.Length -gt 64 -or $PresetApp -eq "general" -or $PresetApp -cnotmatch '^[a-z0-9]+(?:[._-][a-z0-9]+)*$') {
    throw "Invalid -App value: $App"
  }
}
$PresetAppTab = ""
if (-not [string]::IsNullOrWhiteSpace($AppTab)) {
  $PresetAppTab = $AppTab.Trim()
  if ($PresetAppTab.Length -gt 64 -or $PresetAppTab -cnotmatch '^[A-Za-z0-9]+(?:[._-][A-Za-z0-9]+)*$') {
    throw "Invalid -AppTab value: $AppTab"
  }
  if ([string]::IsNullOrEmpty($PresetApp)) {
    $PresetAppTab = ""
  }
}

# Pick the release asset architecture for this machine: native ARM64 Windows uses
# the arm64 build, everything else (x64 or x64-emulated) uses amd64.
$Arch = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
if ($env:PROCESSOR_ARCHITECTURE -ne "AMD64" -and $env:PROCESSOR_ARCHITEW6432 -ne "AMD64" -and $env:PROCESSOR_ARCHITECTURE -ne "ARM64") {
  throw "Hoxi Windows installer requires 64-bit Windows (x64 / AMD64 or ARM64)."
}

$Repo = "hoxiai/hoxi"
$ApiUrl = if ([string]::IsNullOrWhiteSpace($Version)) {
  "https://api.github.com/repos/$Repo/releases/latest"
} else {
  $CleanVer = $Version.Trim().TrimStart("v", "V")
  "https://api.github.com/repos/$Repo/releases/tags/v$CleanVer"
}

Write-Host "==> Fetching Hoxi release metadata from GitHub..." -ForegroundColor Cyan
$Headers = @{ "User-Agent" = "Hoxi-Windows-Installer" }
$RestParams = @{ Uri = $ApiUrl; Headers = $Headers; Method = "Get" }
if (-not [string]::IsNullOrWhiteSpace($Proxy)) {
  $RestParams["Proxy"] = $Proxy
}
$Release = Invoke-RestMethod @RestParams
$TagName = [string]$Release.tag_name
$Ver = $TagName.TrimStart("v", "V")
if ([string]::IsNullOrWhiteSpace($Ver)) {
  throw "Unable to determine release version from $ApiUrl"
}

$SetupName = "Hoxi-$Ver-windows-$Arch-setup.exe"
$ZipName   = "Hoxi-$Ver-windows-$Arch.zip"

$SetupAsset = $Release.assets | Where-Object { $_.name -eq $SetupName } | Select-Object -First 1
$ZipAsset   = $Release.assets | Where-Object { $_.name -eq $ZipName }   | Select-Object -First 1

function Build-MirrorUrl {
  param(
    [Parameter(Mandatory = $true)][string]$Prefix,
    [Parameter(Mandatory = $true)][string]$OfficialUrl,
    [Parameter(Mandatory = $true)][string]$FileName
  )
  $CleanPrefix = $Prefix.Trim().TrimEnd("/")
  if ($CleanPrefix -notmatch "^https://[^/\s]+") {
    throw "Mirror URL must use HTTPS: $Prefix"
  }
  if ($CleanPrefix -match "^https://[^/]+/.+") {
    return "$CleanPrefix/v$Ver/$FileName"
  }
  return "$CleanPrefix/$OfficialUrl"
}

function Invoke-HoxiDownload {
  param(
    [Parameter(Mandatory = $true)][string]$Uri,
    [Parameter(Mandatory = $true)][string]$OutFile
  )
  $WebParams = @{ Uri = $Uri; OutFile = $OutFile; UseBasicParsing = $true }
  if (-not [string]::IsNullOrWhiteSpace($Proxy)) {
    $WebParams["Proxy"] = $Proxy
  }
  Invoke-WebRequest @WebParams
}

function Get-VerifiedDownload {
  param(
    [Parameter(Mandatory = $true)][string]$AssetUrl,
    [Parameter(Mandatory = $true)][string]$FileName
  )
  $TempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("hoxi-install-" + [Guid]::NewGuid().ToString("N"))
  New-Item -ItemType Directory -Path $TempDir -Force | Out-Null
  $OutFile = Join-Path $TempDir $FileName
  $ShaFile = "$OutFile.sha256"
  $ShaUrl  = "$AssetUrl.sha256"

  # Security invariant: SHA-256 sidecar is always fetched from the official origin,
  # never from a user-supplied mirror.
  Write-Host "==> Fetching official SHA-256 checksum for $FileName..." -ForegroundColor Cyan
  Invoke-HoxiDownload -Uri $ShaUrl -OutFile $ShaFile

  $Downloaded = $false
  if (-not [string]::IsNullOrWhiteSpace($Mirror)) {
    $MirrorUrl = Build-MirrorUrl -Prefix $Mirror -OfficialUrl $AssetUrl -FileName $FileName
    Write-Host "==> Downloading $FileName via mirror..." -ForegroundColor Cyan
    try {
      Invoke-HoxiDownload -Uri $MirrorUrl -OutFile $OutFile
      $Downloaded = $true
    } catch {
      Write-Host "==> Mirror download failed; falling back to official release URL..." -ForegroundColor Yellow
    }
  }
  if (-not $Downloaded) {
    Write-Host "==> Downloading $FileName..." -ForegroundColor Cyan
    Invoke-HoxiDownload -Uri $AssetUrl -OutFile $OutFile
  }

  $RawSha = (Get-Content -Path $ShaFile -Raw).Trim()
  $ExpectedSha = ($RawSha -split "\s+" | Where-Object { $_ -match "^[0-9a-fA-F]{64}$" } | Select-Object -First 1)
  if ([string]::IsNullOrWhiteSpace($ExpectedSha)) {
    Remove-Item -Recurse -Force $TempDir -ErrorAction SilentlyContinue
    throw "Missing or invalid SHA-256 checksum in $ShaUrl"
  }

  $ActualSha = (Get-FileHash -Path $OutFile -Algorithm SHA256).Hash
  if ($ActualSha.ToLowerInvariant() -ne $ExpectedSha.ToLowerInvariant()) {
    Remove-Item -Recurse -Force $TempDir -ErrorAction SilentlyContinue
    throw "SHA-256 verification failed for $FileName (expected $ExpectedSha, got $ActualSha)"
  }
  Write-Host "==> Verified SHA-256: $($ActualSha.ToLowerInvariant())" -ForegroundColor Green
  return @{ TempDir = $TempDir; FilePath = $OutFile }
}

function Add-UserPathEntry {
  param([Parameter(Mandatory = $true)][string]$Dir)
  $CurrentUserPath = [Environment]::GetEnvironmentVariable("Path", "User")
  $Parts = if ([string]::IsNullOrWhiteSpace($CurrentUserPath)) { @() } else { $CurrentUserPath -split ";" }
  $Normalized = $Dir.TrimEnd("\")
  $AlreadyPresent = $false
  foreach ($p in $Parts) {
    if ($p.Trim().TrimEnd("\") -ieq $Normalized) {
      $AlreadyPresent = $true
      break
    }
  }
  if (-not $AlreadyPresent) {
    $NewPath = if ([string]::IsNullOrWhiteSpace($CurrentUserPath)) { $Dir } else { "$CurrentUserPath;$Dir" }
    [Environment]::SetEnvironmentVariable("Path", $NewPath, "User")
    $env:Path = "$env:Path;$Dir"
  }
}

if ($SetupAsset -and -not $Portable) {
  $Downloaded = Get-VerifiedDownload -AssetUrl $SetupAsset.browser_download_url -FileName $SetupName
  try {
    Write-Host "==> Running Hoxi Setup Installer ($Ver)..." -ForegroundColor Cyan
    $SetupArgs = @("/S")
    if (-not [string]::IsNullOrEmpty($PresetApp)) {
      $SetupArgs += "/APP=$PresetApp"
      if (-not [string]::IsNullOrEmpty($PresetAppTab)) {
        $SetupArgs += "/APPTAB=$PresetAppTab"
      }
    }
    $SetupArgs += "/D=$InstallDir"
    $Proc = Start-Process -FilePath $Downloaded.FilePath -ArgumentList $SetupArgs -Wait -PassThru
    if ($Proc.ExitCode -ne 0) {
      throw "Hoxi Setup exited with code $($Proc.ExitCode)"
    }
  } finally {
    Remove-Item -Recurse -Force $Downloaded.TempDir -ErrorAction SilentlyContinue
  }
} elseif ($ZipAsset) {
  $Downloaded = Get-VerifiedDownload -AssetUrl $ZipAsset.browser_download_url -FileName $ZipName
  try {
    Get-Process -Name "Hoxi" -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
    foreach ($SidecarName in @("opencode", "sqlite3")) {
      $LegacySidecar = Join-Path $InstallDir "$SidecarName.exe"
      if (Test-Path $LegacySidecar) {
        Get-Process -Name $SidecarName -ErrorAction SilentlyContinue |
          Where-Object { $_.Path -and ($_.Path -ieq $LegacySidecar) } |
          Stop-Process -Force -ErrorAction SilentlyContinue
        Remove-Item -Force $LegacySidecar -ErrorAction SilentlyContinue
      }
    }
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    Write-Host "==> Extracting Hoxi $Ver to $InstallDir..." -ForegroundColor Cyan
    Expand-Archive -Path $Downloaded.FilePath -DestinationPath $InstallDir -Force

    $ExePath = Join-Path $InstallDir "Hoxi.exe"
    if (-not (Test-Path $ExePath)) {
      throw "Extracted archive did not contain Hoxi.exe"
    }

    if ($Portable) {
      $PortableMarker = Join-Path $InstallDir ".portable"
      if (-not (Test-Path $PortableMarker)) {
        Set-Content -Path $PortableMarker -Value "portable" -Encoding Ascii
      }
      Write-Host "==> Configured portable installation (.portable) without modifying registry, shortcuts, or user PATH" -ForegroundColor Green
    } else {
      # Create Start Menu & Desktop shortcuts
      $WshShell = New-Object -ComObject WScript.Shell
      $StartMenuShortcut = Join-Path ([Environment]::GetFolderPath("Programs")) "Hoxi.lnk"
      $DesktopShortcut   = Join-Path ([Environment]::GetFolderPath("Desktop")) "Hoxi.lnk"
      foreach ($ShortcutPath in @($StartMenuShortcut, $DesktopShortcut)) {
        $Shortcut = $WshShell.CreateShortcut($ShortcutPath)
        $Shortcut.TargetPath = $ExePath
        $Shortcut.WorkingDirectory = $InstallDir
        $Shortcut.IconLocation = "$ExePath,0"
        $Shortcut.Description = "Hoxi — Native AI Engineering Command Center"
        $Shortcut.Save()
      }

      # Register hoxi:// custom URL scheme under HKCU
      $ProtoKey = "HKCU:\Software\Classes\hoxi"
      New-Item -Path "$ProtoKey\DefaultIcon" -Force | Out-Null
      New-Item -Path "$ProtoKey\shell\open\command" -Force | Out-Null
      Set-ItemProperty -Path $ProtoKey -Name "(Default)" -Value "URL:Hoxi Protocol"
      Set-ItemProperty -Path $ProtoKey -Name "URL Protocol" -Value ""
      Set-ItemProperty -Path "$ProtoKey\DefaultIcon" -Name "(Default)" -Value "`"$ExePath`",0"
      Set-ItemProperty -Path "$ProtoKey\shell\open\command" -Name "(Default)" -Value "`"$ExePath`" `"%1`""
      $ToastAppId = "HKCU:\Software\Classes\AppUserModelId\Hoxi"
      New-Item -Path $ToastAppId -Force | Out-Null
      Set-ItemProperty -Path $ToastAppId -Name "DisplayName" -Value "Hoxi"
    }
  } finally {
    Remove-Item -Recurse -Force $Downloaded.TempDir -ErrorAction SilentlyContinue
  }
} else {
  throw "No Windows release asset found for Hoxi v$Ver"
}

if (-not $Portable) {
  Add-UserPathEntry -Dir $InstallDir
}

if (-not [string]::IsNullOrEmpty($PresetApp)) {
  $HoxiHome = if (-not [string]::IsNullOrWhiteSpace($env:HOXI_HOME)) { $env:HOXI_HOME } else { Join-Path $env:USERPROFILE ".hoxi" }
  $WorkSeedDir = Join-Path $HoxiHome "work"
  foreach ($d in @($HoxiHome, $WorkSeedDir)) {
    if (Test-Path -LiteralPath $d) {
      $attr = (Get-Item -LiteralPath $d -Force -ErrorAction SilentlyContinue).Attributes
      if ($attr -and (($attr -band [System.IO.FileAttributes]::ReparsePoint) -ne 0)) {
        throw "Refusing to write preset seed into reparse point directory: $d"
      }
    }
  }
  New-Item -ItemType Directory -Path $WorkSeedDir -Force | Out-Null
  $SeedObj = [ordered]@{
    schemaVersion  = "hoxi.channel-seed/v1"
    channelId      = $PresetApp
    defaultSurface = "work"
    defaultAppId   = $PresetApp
    skipOnboarding = $true
    shellMode      = "app-focused"
  }
  if (-not [string]::IsNullOrEmpty($PresetAppTab)) {
    $SeedObj["defaultTab"] = $PresetAppTab
  }
  $SeedJson = ($SeedObj | ConvertTo-Json -Depth 4) + "`n"
  $SeedDst = Join-Path $WorkSeedDir "channel-seed.json"
  $SeedTmp = Join-Path $WorkSeedDir (".channel-seed." + [System.Guid]::NewGuid().ToString("N") + ".tmp")
  [System.IO.File]::WriteAllText($SeedTmp, $SeedJson, (New-Object System.Text.UTF8Encoding($false)))
  Move-Item -LiteralPath $SeedTmp -Destination $SeedDst -Force
  Write-Host "==> Configured preset launch app: $PresetApp$(if ($PresetAppTab) { " (tab: $PresetAppTab)" })" -ForegroundColor Green
}

$InstalledExe = Join-Path $InstallDir "Hoxi.exe"
Write-Host "==> Hoxi v$Ver installed to $InstallDir" -ForegroundColor Green

if (-not $NoLaunch -and (Test-Path $InstalledExe)) {
  Write-Host "==> Launching Hoxi..." -ForegroundColor Cyan
  Start-Process -FilePath $InstalledExe
}
