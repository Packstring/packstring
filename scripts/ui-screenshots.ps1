<#
.SYNOPSIS
  Screenshots every page of the UI in demo mode, in light and dark.

.DESCRIPTION
  Start the demo first (`npm run demo` in frontend), then run this script.
  It uses headless Microsoft Edge (or Chrome) to load each page with the
  made-up demo data, so the images show no details from this machine.

.EXAMPLE
  .\scripts\ui-screenshots.ps1 -Out shots
  .\scripts\ui-screenshots.ps1 -Pages lanes,performance,catalog -Themes light -Width 1440 -Height 900
#>
[CmdletBinding()]
param(
    [string]$Out = 'ui-screenshots',
    [string[]]$Pages = @('lanes', 'llama-swap', 'models', 'explore', 'catalog', 'performance', 'history', 'logs', 'config', 'settings'),
    [string[]]$Themes = @('light', 'dark'),
    [int]$Width = 1280,
    [int]$Height = 800,
    [string]$Url = 'http://localhost:9246/'
)

$ErrorActionPreference = 'Stop'
# `-File` passes "a,b" as one string; accept either form.
$Pages = $Pages -split ',' | Where-Object { $_ }
$Themes = $Themes -split ',' | Where-Object { $_ }

$browser = @(
    "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe",
    "$env:ProgramFiles\Microsoft\Edge\Application\msedge.exe",
    "$env:ProgramFiles\Google\Chrome\Application\chrome.exe"
) | Where-Object { Test-Path $_ } | Select-Object -First 1
if (-not $browser) { throw 'Microsoft Edge or Google Chrome is needed for headless screenshots.' }

try {
    Invoke-WebRequest -Uri $Url -UseBasicParsing -TimeoutSec 5 | Out-Null
} catch {
    throw "The demo isn't running at $Url. Start it with: cd frontend; npm run demo"
}

New-Item -ItemType Directory -Force -Path $Out | Out-Null
$outDir = (Resolve-Path $Out).Path
# A throwaway profile, so the user's own browser profile is never touched.
$profileDir = Join-Path ([IO.Path]::GetTempPath()) ("packstring-shots-" + [guid]::NewGuid())

try {
    foreach ($theme in $Themes) {
        foreach ($page in $Pages) {
            # "host:workstation" -> host-workstation-light.png (no colons in file names)
            $file = Join-Path $outDir ("{0}-{1}.png" -f ($page -replace ':', '-'), $theme)
            $browserArgs = @(
                '--headless=new', '--disable-gpu', '--hide-scrollbars', '--no-first-run',
                "--user-data-dir=$profileDir",
                "--window-size=$Width,$Height",
                '--virtual-time-budget=4000',
                "--screenshot=$file"
            )
            if ($theme -eq 'dark') { $browserArgs += '--force-dark-mode', '--blink-settings=preferredColorScheme=0' }
            else { $browserArgs += '--blink-settings=preferredColorScheme=1' }
            $browserArgs += "$Url#$page"
            # The browser logs harmless noise to stderr; PowerShell 5.1 would
            # treat that as an error under 'Stop'.
            $ErrorActionPreference = 'Continue'
            & $browser @browserArgs 2>&1 | Out-Null
            $ErrorActionPreference = 'Stop'
            if (-not (Test-Path $file)) { throw "No screenshot was written for $page ($theme)." }
            Write-Host "Wrote $file"
        }
    }
} finally {
    Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $profileDir
}
