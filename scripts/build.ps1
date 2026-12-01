[CmdletBinding()]
param(
    [switch]$Agent
)

$ErrorActionPreference = 'Stop'

function Find-Tool([string]$Name, [string]$Hint) {
    $tool = Get-Command $Name -ErrorAction SilentlyContinue
    if (-not $tool) {
        throw "$Name was not found on PATH. $Hint"
    }
    return $tool.Source
}

function Invoke-Native([string]$FilePath, [string[]]$Arguments) {
    & $FilePath @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "$FilePath failed with exit code $LASTEXITCODE"
    }
}

function Invoke-NativeOutput([string]$FilePath, [string[]]$Arguments) {
    $output = & $FilePath @Arguments 2>&1
    if ($LASTEXITCODE -ne 0) {
        throw "$FilePath failed with exit code $LASTEXITCODE`n$($output -join "`n")"
    }
    return ($output -join "`n").Trim()
}

$go = Find-Tool 'go' 'Install Go 1.26 or newer from https://go.dev/dl/. Then open a new PowerShell window.'
$node = Find-Tool 'node' 'Install Node.js 22 from https://nodejs.org/. Then open a new PowerShell window.'
$npm = Find-Tool 'npm' 'Install Node.js 22, which includes npm. Then open a new PowerShell window.'
$git = Find-Tool 'git' 'Install Git for Windows from https://git-scm.com/download/win. Then open a new PowerShell window.'

$goVersion = Invoke-NativeOutput $go @('version')
if ($goVersion -notmatch 'go(?<major>\d+)\.(?<minor>\d+)') {
    throw "Could not read the Go version from '$goVersion'. Install Go 1.26 or newer."
}
if ([int]$Matches.major -lt 1 -or ([int]$Matches.major -eq 1 -and [int]$Matches.minor -lt 26)) {
    throw "Packstring needs Go 1.26 or newer (go.mod requires 1.26.0); found $goVersion. Install Go from https://go.dev/dl/."
}

$nodeVersion = Invoke-NativeOutput $node @('--version')
if ($nodeVersion -notmatch '^v(?<major>\d+)\.') {
    throw "Could not read the Node.js version from '$nodeVersion'. Install Node.js 22 from https://nodejs.org/."
}
if ([int]$Matches.major -ne 22) {
    throw "Packstring needs Node.js 22.x; found $nodeVersion. Install Node.js 22 from https://nodejs.org/."
}

$gitVersion = Invoke-NativeOutput $git @('--version')
Write-Host "Using $goVersion, $nodeVersion and $gitVersion."

$repoRoot = Split-Path -Parent $PSScriptRoot
$goBin = Invoke-NativeOutput $go @('env', 'GOBIN')
if ([string]::IsNullOrWhiteSpace($goBin)) {
    $goPath = Invoke-NativeOutput $go @('env', 'GOPATH')
    $goBin = Join-Path ($goPath -split [IO.Path]::PathSeparator | Select-Object -First 1) 'bin'
}

Write-Host 'Installing the pinned Wails and Task CLIs.'
Invoke-Native $go @('install', 'github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0')
Invoke-Native $go @('install', 'github.com/go-task/task/v3/cmd/task@v3.53.1')

$wailsName = if ($IsWindows -or $env:OS -eq 'Windows_NT') { 'wails3.exe' } else { 'wails3' }
$wails = Join-Path $goBin $wailsName
if (-not (Test-Path -LiteralPath $wails)) {
    throw "Wails was installed but '$wails' was not found. Check GOBIN or add the Go bin directory to PATH."
}

Push-Location $repoRoot
try {
    Write-Host 'Installing frontend dependencies with npm ci.'
    Push-Location (Join-Path $repoRoot 'frontend')
    try {
        Invoke-Native $npm @('ci')
    }
    finally {
        Pop-Location
    }

    Write-Host 'Generating Wails TypeScript bindings.'
    Invoke-Native $wails @('generate', 'bindings', '-ts', '-i', '-clean=true')

    Write-Host 'Building Packstring.'
    Invoke-Native $wails @('build')

    $exe = Join-Path $repoRoot 'bin\packstring.exe'
    if (-not (Test-Path -LiteralPath $exe)) {
        throw "Wails completed but '$exe' was not produced."
    }
    Write-Host "Packstring executable: $exe"

    if ($Agent) {
        Write-Host 'Building the Linux agent tarball.'
        Invoke-Native $go @('run', './internal/cmd/package-agent', '-version', '0.0.0-local')
        $agent = Join-Path $repoRoot 'dist\packstring-agent-0.0.0-local-linux-amd64.tar.gz'
        if (-not (Test-Path -LiteralPath $agent)) {
            throw "The agent command completed but '$agent' was not produced."
        }
        Write-Host "Linux agent tarball: $agent"
    }
}
finally {
    Pop-Location
}
