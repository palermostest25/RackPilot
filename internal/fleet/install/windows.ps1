param([string]$Base, [string]$Artifact, [string]$Checksum, [string]$CAFile)
$ErrorActionPreference = 'Stop'
$dir = Join-Path $env:ProgramFiles 'RackPilotAgent'
if (Test-Path $dir) { throw 'Existing agent files found. Revoke and uninstall before enrolling again.' }
New-Item -ItemType Directory -Path $dir | Out-Null
icacls.exe $dir /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' | Out-Null
if ($LASTEXITCODE) { throw 'Failed to protect identity folder' }
$bin = Join-Path $dir 'rackpilot-agent.exe'
if ($CAFile) {
 curl.exe -fsS --cacert $CAFile --max-time 120 "$Base/api/v1/enroll/download/$Artifact" -o $bin
 if ($LASTEXITCODE) { throw 'Agent download failed' }
} else {
 Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -Uri "$Base/api/v1/enroll/download/$Artifact" -OutFile $bin
}
if ((Get-FileHash $bin -Algorithm SHA256).Hash -ne $Checksum) { throw 'Invalid agent checksum' }
$code = Read-Host 'One-time token' -AsSecureString
$ptr = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($code)
try {
 [Runtime.InteropServices.Marshal]::PtrToStringBSTR($ptr) | & $bin enroll $Base $CAFile
 if ($LASTEXITCODE) { throw 'Enrollment failed' }
} finally { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($ptr); $code.Dispose() }
New-Service -Name RackPilotAgent -BinaryPathName ('"' + $bin + '" run') -StartupType Automatic -DisplayName 'RackPilot outbound agent'
sc.exe failure RackPilotAgent reset= 86400 actions= restart/15000/restart/30000/restart/60000
if ($LASTEXITCODE) { throw 'Failed to configure service recovery' }
Start-Service RackPilotAgent
