# =============================================================================
# proxy-rotator install script for Windows
# =============================================================================
# Usage:
#   powershell -ExecutionPolicy Bypass -File install.ps1
#   # or from remote:
#   irm https://raw.githubusercontent.com/LimonTH/proxy-rotator/main/install.ps1 | iex
# =============================================================================

$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"

$Repo = "LimonTH/proxy-rotator"
$BinaryName = "proxy-rotator-win-x64.exe"

function Write-Info  { Write-Host "[INFO] $args" -ForegroundColor Cyan }
function Write-Ok    { Write-Host "[OK]   $args" -ForegroundColor Green }
function Write-Warn  { Write-Host "[WARN] $args" -ForegroundColor Yellow }
function Write-Error { Write-Host "[ERROR] $args" -ForegroundColor Red; exit 1 }

# --- Detect architecture ---
$Arch = if ([Environment]::Is64BitOperatingSystem) { "x64" } else { "x86" }
$BinaryName = "proxy-rotator-win-$Arch.exe"

# --- Determine install directory ---
$InstallDir = $env:ProgramFiles + "\proxy-rotator"
$ConfigDir = $env:ProgramData + "\proxy-rotator"

# --- Check if local files exist ---
$ScriptPath = Split-Path -Parent $MyInvocation.MyCommand.Definition
$LocalBinary = if (Test-Path "$ScriptPath\$BinaryName") { "$ScriptPath\$BinaryName" } else { $null }
$LocalConfig = if (Test-Path "$ScriptPath\config.toml") { "$ScriptPath\config.toml" } else { $null }

# --- Determine binary source ---
if ($LocalBinary) {
    Write-Info "Found local binary: $LocalBinary"
    $BinarySource = $LocalBinary
}
elseif (Get-Command "go" -ErrorAction SilentlyContinue) {
    Write-Info "Building from source..."
    Push-Location $ScriptPath
    go build -o "$env:TEMP\$BinaryName" .
    Pop-Location
    $BinarySource = "$env:TEMP\$BinaryName"
}
else {
    Write-Info "Downloading latest release from GitHub..."
    try {
        $latestUrl = "https://api.github.com/repos/$Repo/releases/latest"
        $release = Invoke-RestMethod -Uri $latestUrl -Headers @{ "User-Agent" = "proxy-rotator-installer" }
        $asset = $release.assets | Where-Object { $_.name -like "proxy-rotator-win-$Arch*" } | Select-Object -First 1
        if (-not $asset) {
            throw "No pre-built binary found for Windows $Arch. Install Go and build from source."
        }
        $downloadUrl = $asset.browser_download_url
        Write-Info "Downloading: $downloadUrl"
        Invoke-WebRequest -Uri $downloadUrl -OutFile "$env:TEMP\$BinaryName"
        $BinarySource = "$env:TEMP\$BinaryName"
    }
    catch {
        if (Get-Command "go" -ErrorAction SilentlyContinue) {
            Write-Warn "Download failed, trying to build from source..."
            Push-Location $ScriptPath
            go build -o "$env:TEMP\$BinaryName" .
            Pop-Location
            $BinarySource = "$env:TEMP\$BinaryName"
        }
        else {
            Write-Error $_
        }
    }
}

# --- Create directories ---
Write-Info "Installing binary to $InstallDir..."
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
New-Item -ItemType Directory -Force -Path $ConfigDir | Out-Null

# --- Copy binary ---
Copy-Item -Path $BinarySource -Destination "$InstallDir\$BinaryName" -Force
Write-Ok "Binary installed: $InstallDir\$BinaryName"

# --- Add to PATH (user level) ---
$userPath = [Environment]::GetEnvironmentVariable("PATH", "User")
if ($userPath -notlike "*$InstallDir*") {
    $newPath = "$InstallDir;$userPath"
    [Environment]::SetEnvironmentVariable("PATH", $newPath, "User")
    $env:PATH = "$InstallDir;$env:PATH"
    Write-Ok "Added $InstallDir to user PATH"
}

# --- Copy config ---
if ($LocalConfig) {
    Copy-Item -Path $LocalConfig -Destination "$ConfigDir\config.toml" -Force
    Write-Ok "Config installed: $ConfigDir\config.toml"
}
else {
    Write-Warn "No config.toml found locally."
    Write-Warn "Create $ConfigDir\config.toml manually."
}

Write-Host ""
Write-Host "========================================" -ForegroundColor Green
Write-Host "  proxy-rotator installed successfully! " -ForegroundColor Green
Write-Host "========================================" -ForegroundColor Green
Write-Host ""
Write-Host "  Binary: $InstallDir\$BinaryName"
Write-Host "  Config: $ConfigDir\config.toml"
Write-Host ""
Write-Host "  Run (after restarting terminal):"
Write-Host "    proxy-rotator-win-x64 --config $ConfigDir\config.toml"
Write-Host ""
Write-Host "  Or run directly:"
Write-Host "    & '$InstallDir\$BinaryName' --config '$ConfigDir\config.toml'"
Write-Host ""