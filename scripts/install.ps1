<#
Installs the Ops-release.ai command line (opsrelease.exe, and oprelease.exe,
its earlier name) on Windows for the current user. No administrator rights.

  irm https://raw.githubusercontent.com/SmartTarun/OpsReport.ai/main/scripts/install.ps1 | iex
  .\install.ps1 -Version v1.2.3       a published release
  .\install.ps1 -From dist\cli        archives you built (scripts/build-cli.sh)

Installs into %LOCALAPPDATA%\Programs\opsrelease and adds it to your PATH.
The archive's SHA-256 is checked against SHA256SUMS before anything is installed.
#>
param(
  [string]$Version = "latest",
  [string]$From = "",
  [string]$Dir = (Join-Path $env:LOCALAPPDATA "Programs\opsrelease"),
  [switch]$NoPath   # leave PATH alone
)
$ErrorActionPreference = "Stop"
$repo = "SmartTarun/OpsReport.ai"
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
$name = "opsrelease_windows_$arch.zip"
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("opsrelease-" + [guid]::NewGuid())
New-Item -ItemType Directory -Force $tmp | Out-Null
try {
  if ($From) {
    Copy-Item (Join-Path $From $name), (Join-Path $From "SHA256SUMS") $tmp
  } else {
    $base = if ($Version -eq "latest") { "https://github.com/$repo/releases/latest/download" } else { "https://github.com/$repo/releases/download/$Version" }
    Write-Host "Downloading $name ($Version)"
    Invoke-WebRequest -UseBasicParsing "$base/$name" -OutFile (Join-Path $tmp $name)
    Invoke-WebRequest -UseBasicParsing "$base/SHA256SUMS" -OutFile (Join-Path $tmp "SHA256SUMS")
  }
  $line = Get-Content (Join-Path $tmp "SHA256SUMS") | Where-Object { $_ -match ("  " + [regex]::Escape($name) + "$") }
  $want = if ($line) { ($line -split "\s+")[0] } else { "" }
  $got = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $name)).Hash.ToLower()
  if (-not $want -or $want -ne $got) { throw "checksum mismatch for $name; nothing installed" }
  Expand-Archive -Force (Join-Path $tmp $name) (Join-Path $tmp "x")
  New-Item -ItemType Directory -Force $Dir | Out-Null
  foreach ($b in "opsrelease.exe", "oprelease.exe") { Copy-Item -Force (Join-Path $tmp "x\$b") (Join-Path $Dir $b) }
  $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
  if (-not $NoPath -and ($userPath -split ";") -notcontains $Dir) {
    [Environment]::SetEnvironmentVariable("Path", ($userPath.TrimEnd(";") + ";" + $Dir), "User")
    Write-Host "Added $Dir to your PATH (open a new terminal to use it)."
  }
  Write-Host ("Installed " + (& (Join-Path $Dir "opsrelease.exe") version) + " in $Dir")
  Write-Host "Next: opsrelease login --server https://<your server>"
} finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
