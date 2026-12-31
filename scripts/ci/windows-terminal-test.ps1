# Runs the desktop app's terminal and notification tests on Windows. A Tauri test program needs
# the version 6 common controls, which only a manifest gives it; without one it
# does not even start (0xc0000139).
$ErrorActionPreference = 'Stop'
Set-Location "$PSScriptRoot/../../apps/dashboard-v2/src-tauri"
New-Item -ItemType Directory -Force ../dist | Out-Null
if (-not (Test-Path ../dist/index.html)) { Set-Content ../dist/index.html 'test' }
$built = cargo test --lib --no-run --message-format=json | ForEach-Object { $_ | ConvertFrom-Json } | Where-Object { $_.executable -and $_.profile.test }
if ($LASTEXITCODE -ne 0 -or -not $built) { throw 'the tests do not build' }
$exe = @($built)[-1].executable
Set-Content "$exe.manifest" @'
<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <dependency><dependentAssembly>
    <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
  </dependentAssembly></dependency>
</assembly>
'@
& $exe terminal notifications --nocapture
exit $LASTEXITCODE
