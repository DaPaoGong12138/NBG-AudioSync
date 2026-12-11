$ErrorActionPreference = 'Stop'

$here = $PSScriptRoot
$src = Split-Path -Parent $here
$dest = Join-Path $env:LOCALAPPDATA 'Programs\AudioLink'

# Stop a running instance gracefully so the exe is not locked during upgrade.
$port = 51789
$cfgPath = Join-Path $dest 'config.json'
if (Test-Path $cfgPath) {
    try { $port = (Get-Content $cfgPath -Raw | ConvertFrom-Json).server.port } catch { }
}
if (Get-Process AudioLink -ErrorAction SilentlyContinue) {
    try {
        Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:$port/api/quit" `
            -ContentType 'application/json' -Body '{}' -TimeoutSec 3 | Out-Null
    } catch { }
    for ($i = 0; $i -lt 24; $i++) {
        Start-Sleep -Milliseconds 500
        if (-not (Get-Process AudioLink -ErrorAction SilentlyContinue)) { break }
    }
    if (Get-Process AudioLink -ErrorAction SilentlyContinue) {
        throw "AudioLink is still running. Quit it from the console, then run the installer again."
    }
}

$exe = Join-Path $src 'dist\AudioLink.exe'
if (-not (Test-Path $exe)) { $exe = Join-Path $here 'AudioLink.exe' }
if (-not (Test-Path $exe)) { throw "AudioLink.exe not found (looked in dist and next to install.ps1)" }

$helper = Join-Path $src 'tools\audiorouter_helper.py'
if (-not (Test-Path $helper)) { $helper = Join-Path $here 'audiorouter_helper.py' }
if (-not (Test-Path $helper)) { $helper = Join-Path $here 'tools\audiorouter_helper.py' }
if (-not (Test-Path $helper)) { throw "audiorouter_helper.py not found" }

New-Item -ItemType Directory -Force -Path $dest | Out-Null
New-Item -ItemType Directory -Force -Path (Join-Path $dest 'runtime') | Out-Null
$copied = $false
for ($i = 0; $i -lt 20; $i++) {
    try {
        Copy-Item $exe (Join-Path $dest 'AudioLink.exe') -Force
        $copied = $true
        break
    } catch {
        Start-Sleep -Milliseconds 500
    }
}
if (-not $copied) { throw "Failed to replace AudioLink.exe (file still in use)" }
Copy-Item $helper (Join-Path $dest 'runtime\audiorouter_helper.py') -Force

$icon = Join-Path $src 'assets\nbg-audio.ico'
if (-not (Test-Path $icon)) { $icon = Join-Path $here 'nbg-audio.ico' }
if (Test-Path $icon) {
    Copy-Item $icon (Join-Path $dest 'nbg-audio.ico') -Force
}

if (-not (Get-Command adb -ErrorAction SilentlyContinue)) {
    Write-Warning "adb was not found in PATH. Install it first, e.g.: scoop install android-clt"
}
if (-not (Get-Command scrcpy -ErrorAction SilentlyContinue)) {
    Write-Warning "scrcpy was not found in PATH. Install it first, e.g.: scoop install scrcpy"
}

$venvPy = Join-Path $dest 'runtime\audiorouter-venv\Scripts\python.exe'
if (-not (Test-Path $venvPy)) {
    $basePy = Get-Command python -ErrorAction SilentlyContinue
    if ($basePy) {
        & $basePy.Source -m venv (Join-Path $dest 'runtime\audiorouter-venv')
    } else {
        Write-Warning "Python 3.10+ not found. Audio sync still works, but output routing and per-device volume are disabled."
    }
}
if (Test-Path $venvPy) {
    try {
        & $venvPy -m pip install --upgrade pip -q
        & $venvPy -m pip install pycaw winappaudiorouter -q
    } catch {
        Write-Warning "Failed to install Python audio packages. Core audio sync still works; routing/volume are disabled."
    }
}

$name = -join ([char]0x97F3,[char]0x9891,[char]0x540C,[char]0x6B65,[char]0x63A7,[char]0x5236,[char]0x53F0)
$ws = New-Object -ComObject WScript.Shell
$lnkPath = Join-Path ([Environment]::GetFolderPath('Desktop')) ($name + '.lnk')
$lnk = $ws.CreateShortcut($lnkPath)
$lnk.TargetPath = Join-Path $dest 'AudioLink.exe'
$lnk.WorkingDirectory = $dest
$installedIcon = Join-Path $dest 'nbg-audio.ico'
if (Test-Path $installedIcon) {
    $lnk.IconLocation = $installedIcon + ',0'
} else {
    $lnk.IconLocation = (Join-Path $dest 'AudioLink.exe') + ',0'
}
$lnk.Description = 'AudioLink Android wireless audio console'
$lnk.Save()

Write-Output "Installed to $dest"
Write-Output "Shortcut: $lnkPath"
