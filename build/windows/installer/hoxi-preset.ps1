#Requires -Version 5.1
<#
.SYNOPSIS
  Extracts an optional preset Work App ID (and optional tab) from the universal
  Hoxi Windows installer at install time without modifying or re-signing the
  installer binary, and writes a strict hoxi.channel-seed/v1 file.

  Resolution order (all strictly validated, fail-closed):
    1. Installer CLI flags in CmdLineFile: /APP=<id> [/APPTAB=<tab>]
    2. Installer filename basename tag: __app-<id>[__tab-<tab>]__
       (immune to browser duplicate suffixes such as " (1)" or " - Copy")
    3. NTFS Zone.Identifier ADS HostUrl query parameters (?app=<id>&tab=<tab>)
       from official Hoxi HTTPS origins only.
#>
[CmdletBinding()]
param(
  [string]$ExePath = "",
  [string]$WorkDir = "",
  [string]$CmdLineFile = "",
  [string]$ZoneContentFile = ""
)

$ErrorActionPreference = "SilentlyContinue"

function Normalize-ValidAppId {
  param([string]$Raw)
  if ([string]::IsNullOrWhiteSpace($Raw)) { return "" }
  $v = $Raw.Trim().ToLowerInvariant()
  if ($v.Length -lt 1 -or $v.Length -gt 64) { return "" }
  if ($v -eq "general") { return "" }
  if ($v -cmatch '^[a-z0-9]+(?:[._-][a-z0-9]+)*$') {
    return $v
  }
  return ""
}

function Normalize-ValidTabId {
  param([string]$Raw)
  if ([string]::IsNullOrWhiteSpace($Raw)) { return "" }
  $v = $Raw.Trim()
  if ($v.Length -lt 1 -or $v.Length -gt 64) { return "" }
  if ($v -cmatch '^[A-Za-z0-9]+(?:[._-][A-Za-z0-9]+)*$') {
    return $v
  }
  return ""
}

function Test-AllowedPresetHost {
  param([string]$HostName)
  if ([string]::IsNullOrWhiteSpace($HostName)) { return $false }
  $h = $HostName.Trim().ToLowerInvariant()
  if ($h -in @("hoxi.ai", "hoxi.work", "cdn.hoxi.dev", "github.com")) {
    return $true
  }
  if ($h.EndsWith(".hoxi.ai") -or $h.EndsWith(".hoxi.work") -or $h.EndsWith(".hoxi.dev")) {
    return $true
  }
  return $false
}

function Parse-PresetFromCmdLine {
  param([string]$RawCmdLine)
  if ([string]::IsNullOrWhiteSpace($RawCmdLine)) {
    return @{ Found = $false; AppId = ""; TabId = "" }
  }
  $appMatch = [regex]::Match($RawCmdLine, '(?i)(?:^|\s)/APP=(?:"([^"]*)"|(\S+))')
  if (-not $appMatch.Success) {
    return @{ Found = $false; AppId = ""; TabId = "" }
  }
  $rawApp = if ($appMatch.Groups[1].Success) { $appMatch.Groups[1].Value } else { $appMatch.Groups[2].Value }
  $appId = Normalize-ValidAppId $rawApp
  if ([string]::IsNullOrEmpty($appId)) {
    return @{ Found = $true; AppId = ""; TabId = "" }
  }
  $tabId = ""
  $tabMatch = [regex]::Match($RawCmdLine, '(?i)(?:^|\s)/APPTAB=(?:"([^"]*)"|(\S+))')
  if ($tabMatch.Success) {
    $rawTab = if ($tabMatch.Groups[1].Success) { $tabMatch.Groups[1].Value } else { $tabMatch.Groups[2].Value }
    $tabId = Normalize-ValidTabId $rawTab
  }
  return @{ Found = $true; AppId = $appId; TabId = $tabId }
}

function Parse-PresetFromFilename {
  param([string]$FullPath)
  if ([string]::IsNullOrWhiteSpace($FullPath)) {
    return @{ Found = $false; AppId = ""; TabId = "" }
  }
  $base = [System.IO.Path]::GetFileName($FullPath)
  if ([string]::IsNullOrWhiteSpace($base)) {
    return @{ Found = $false; AppId = ""; TabId = "" }
  }
  # Match closed double-underscore delimited tag inside basename only.
  $m = [regex]::Match($base, '(?i)__app-((?:(?!__)[^\s\\/])+)(?:__tab-((?:(?!__)[^\s\\/])+))?__')
  if (-not $m.Success) {
    return @{ Found = $false; AppId = ""; TabId = "" }
  }
  $appId = Normalize-ValidAppId $m.Groups[1].Value
  if ([string]::IsNullOrEmpty($appId)) {
    return @{ Found = $true; AppId = ""; TabId = "" }
  }
  $tabId = ""
  if ($m.Groups[2].Success) {
    $tabId = Normalize-ValidTabId $m.Groups[2].Value
  }
  return @{ Found = $true; AppId = $appId; TabId = $tabId }
}

function Parse-PresetFromZoneLines {
  param([string[]]$Lines)
  if (-not $Lines -or $Lines.Count -eq 0) {
    return @{ Found = $false; AppId = ""; TabId = "" }
  }
  foreach ($line in $Lines) {
    if ($line -notmatch '^\s*HostUrl=(.+)$') { continue }
    $rawUrl = $Matches[1].Trim()
    [System.Uri]$uri = $null
    if (-not [System.Uri]::TryCreate($rawUrl, [System.UriKind]::Absolute, [ref]$uri)) { continue }
    if ($uri.Scheme -ne "https") { continue }
    if (-not [string]::IsNullOrEmpty($uri.UserInfo)) { continue }
    if (-not (Test-AllowedPresetHost $uri.DnsSafeHost)) { continue }

    $query = $uri.Query.TrimStart('?')
    if ([string]::IsNullOrWhiteSpace($query)) { continue }

    $rawApp = ""
    $rawTab = ""
    foreach ($pair in ($query -split '&')) {
      if ([string]::IsNullOrWhiteSpace($pair)) { continue }
      $eq = $pair.IndexOf('=')
      if ($eq -lt 1) { continue }
      $k = $pair.Substring(0, $eq).Trim().ToLowerInvariant()
      $valEnc = $pair.Substring($eq + 1) -replace '\+', ' '
      try {
        $v = [System.Uri]::UnescapeDataString($valEnc)
      } catch {
        continue
      }
      if ($k -eq "app" -and [string]::IsNullOrEmpty($rawApp)) {
        $rawApp = $v
      } elseif (($k -eq "tab" -or $k -eq "app_tab") -and [string]::IsNullOrEmpty($rawTab)) {
        $rawTab = $v
      }
    }

    if (-not [string]::IsNullOrEmpty($rawApp)) {
      $appId = Normalize-ValidAppId $rawApp
      if ([string]::IsNullOrEmpty($appId)) {
        return @{ Found = $true; AppId = ""; TabId = "" }
      }
      $tabId = Normalize-ValidTabId $rawTab
      return @{ Found = $true; AppId = $appId; TabId = $tabId }
    }
  }
  return @{ Found = $false; AppId = ""; TabId = "" }
}

function Write-ChannelSeedAtomic {
  param(
    [Parameter(Mandatory = $true)][string]$TargetWorkDir,
    [Parameter(Mandatory = $true)][string]$AppId,
    [string]$TabId = ""
  )
  $parentDir = Split-Path -Parent $TargetWorkDir
  foreach ($d in @($parentDir, $TargetWorkDir)) {
    if (-not [string]::IsNullOrWhiteSpace($d) -and (Test-Path -LiteralPath $d)) {
      $attr = (Get-Item -LiteralPath $d -Force -ErrorAction SilentlyContinue).Attributes
      if ($attr -and (($attr -band [System.IO.FileAttributes]::ReparsePoint) -ne 0)) {
        return
      }
    }
  }
  New-Item -ItemType Directory -Path $TargetWorkDir -Force | Out-Null
  $seedObj = [ordered]@{
    schemaVersion  = "hoxi.channel-seed/v1"
    channelId      = $AppId
    defaultSurface = "work"
    defaultAppId   = $AppId
    skipOnboarding = $true
    shellMode      = "app-focused"
  }
  if (-not [string]::IsNullOrEmpty($TabId)) {
    $seedObj["defaultTab"] = $TabId
  }
  $json = ($seedObj | ConvertTo-Json -Depth 4) + "`n"
  $dst = Join-Path $TargetWorkDir "channel-seed.json"
  $tmp = Join-Path $TargetWorkDir (".channel-seed." + [System.Guid]::NewGuid().ToString("N") + ".tmp")
  $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
  try {
    [System.IO.File]::WriteAllText($tmp, $json, $utf8NoBom)
    Move-Item -LiteralPath $tmp -Destination $dst -Force
  } catch {
    if (Test-Path -LiteralPath $tmp) {
      Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
    }
  }
}

$resolved = @{ Found = $false; AppId = ""; TabId = "" }

if (-not [string]::IsNullOrWhiteSpace($CmdLineFile) -and (Test-Path -LiteralPath $CmdLineFile -PathType Leaf)) {
  $cmdRaw = Get-Content -LiteralPath $CmdLineFile -Raw -ErrorAction SilentlyContinue
  $resolved = Parse-PresetFromCmdLine $cmdRaw
}

if (-not $resolved.Found -and -not [string]::IsNullOrWhiteSpace($ExePath)) {
  $resolved = Parse-PresetFromFilename $ExePath
}

if (-not $resolved.Found) {
  $zoneLines = $null
  if (-not [string]::IsNullOrWhiteSpace($ZoneContentFile) -and (Test-Path -LiteralPath $ZoneContentFile -PathType Leaf)) {
    $zoneLines = Get-Content -LiteralPath $ZoneContentFile -ErrorAction SilentlyContinue
  } elseif (-not [string]::IsNullOrWhiteSpace($ExePath)) {
    $zoneLines = Get-Content -LiteralPath ($ExePath + ":Zone.Identifier") -ErrorAction SilentlyContinue
  }
  if ($zoneLines) {
    $resolved = Parse-PresetFromZoneLines $zoneLines
  }
}

if (-not [string]::IsNullOrEmpty($resolved.AppId) -and -not [string]::IsNullOrWhiteSpace($WorkDir)) {
  Write-ChannelSeedAtomic -TargetWorkDir $WorkDir -AppId $resolved.AppId -TabId $resolved.TabId
}

exit 0
