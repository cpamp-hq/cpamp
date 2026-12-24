$ErrorActionPreference = 'Stop'

$ScriptDir = if ($PSScriptRoot) { $PSScriptRoot } else { Split-Path -Parent $MyInvocation.MyCommand.Path }
$ScriptName = Split-Path -Leaf $MyInvocation.MyCommand.Path
$AppName = 'cpamp'
if (($ScriptName -like 'cpa-manager-plusctl*') -or ((-not (Test-Path -LiteralPath (Join-Path $ScriptDir 'cpamp.exe'))) -and (Test-Path -LiteralPath (Join-Path $ScriptDir 'cpa-manager-plus.exe')))) {
  $AppName = 'cpa-manager-plus'
}
$HomeDir = if ($env:CPAMP_HOME) {
  $env:CPAMP_HOME
} elseif ($env:CPA_MANAGER_PLUS_HOME) {
  $env:CPA_MANAGER_PLUS_HOME
} elseif ((Split-Path -Leaf $ScriptDir) -ieq 'bin' -and ((Test-Path -LiteralPath (Join-Path $ScriptDir 'cpamp.exe')) -or (Test-Path -LiteralPath (Join-Path $ScriptDir 'cpamp-launcher.exe')))) {
  Split-Path -Parent $ScriptDir
} else {
  $ScriptDir
}
$DefaultRunDir = Join-Path $HomeDir 'run'
$DefaultLogDir = Join-Path $HomeDir 'logs'
$DefaultDataDir = Join-Path $HomeDir 'data'
$BinOverride = if ($env:CPAMP_BIN) { $env:CPAMP_BIN } else { $env:CPA_MANAGER_PLUS_BIN }
$RunDirOverride = if ($env:CPAMP_RUN_DIR) { $env:CPAMP_RUN_DIR } else { $env:CPA_MANAGER_PLUS_RUN_DIR }
$LogDirOverride = if ($env:CPAMP_LOG_DIR) { $env:CPAMP_LOG_DIR } else { $env:CPA_MANAGER_PLUS_LOG_DIR }
$DataDirOverride = if ($env:USAGE_DATA_DIR) { $env:USAGE_DATA_DIR } elseif ($env:CPAMP_DATA_DIR) { $env:CPAMP_DATA_DIR } else { $env:CPA_MANAGER_PLUS_DATA_DIR }
$PidFileOverride = if ($env:CPAMP_PID_FILE) { $env:CPAMP_PID_FILE } else { $env:CPA_MANAGER_PLUS_PID_FILE }
$LogFileOverride = if ($env:CPAMP_LOG_FILE) { $env:CPAMP_LOG_FILE } else { $env:CPA_MANAGER_PLUS_LOG_FILE }
$ErrLogFileOverride = if ($env:CPAMP_ERR_LOG_FILE) { $env:CPAMP_ERR_LOG_FILE } else { $env:CPA_MANAGER_PLUS_ERR_LOG_FILE }
$RunDirIsDefault = -not $RunDirOverride
$LogDirIsDefault = -not $LogDirOverride
$DataDirIsDefault = -not $DataDirOverride
$Binary = if ($BinOverride) { $BinOverride } else { Join-Path $ScriptDir "$AppName.exe" }
$RunDir = if ($RunDirOverride) { $RunDirOverride } else { $DefaultRunDir }
$LogDir = if ($LogDirOverride) { $LogDirOverride } else { $DefaultLogDir }
$DataDir = if ($DataDirOverride) { $DataDirOverride } else { $DefaultDataDir }
$PidFile = if ($PidFileOverride) { $PidFileOverride } else { Join-Path $RunDir "$AppName.pid" }
$LogFile = if ($LogFileOverride) { $LogFileOverride } else { Join-Path $LogDir "$AppName.log" }
$ErrLogFile = if ($ErrLogFileOverride) { $ErrLogFileOverride } else { Join-Path $LogDir "$AppName.err.log" }
$V2BinDir = if ($env:CPAMP_BIN_DIR) { $env:CPAMP_BIN_DIR } else { Join-Path $HomeDir 'bin' }
$V2LauncherBin = if ($env:CPAMP_LAUNCHER) { $env:CPAMP_LAUNCHER } else { Join-Path $V2BinDir 'cpamp-launcher.exe' }
$V2ManagerBin = if ($env:CPAMP_MANAGER_BIN) { $env:CPAMP_MANAGER_BIN } else { Join-Path $V2BinDir 'cpamp.exe' }
$V2IngressBin = if ($env:CPAMP_INGRESS_BIN) { $env:CPAMP_INGRESS_BIN } else { Join-Path $V2BinDir 'cpamp-ingress.exe' }
$V2SupervisorBin = if ($env:CPAMP_RUNTIME_SUPERVISOR_BIN) { $env:CPAMP_RUNTIME_SUPERVISOR_BIN } else { Join-Path $V2BinDir 'cpamp-runtime-supervisor.exe' }
$CurrentUserSid = [System.Security.Principal.WindowsIdentity]::GetCurrent().User

function Show-Usage {
  Write-Host @"
Usage: .\cpampctl.ps1 <command> [args...]

Commands:
  start [args...]        Start cpamp in the background
  stop                   Stop the background process(es)
  restart                Restart the background process(es)
  status                 Show process status
  logs [lines|-f|--follow]
                         Print recent logs, or follow with -f/--follow
  migrate-from-v1 [opts] Migrate a 1.x Native installation to v2 Native

migrate-from-v1 options:
  --from-dir PATH          1.x Native installation directory (required)
  --scratch-dir PATH       Optional isolated scratch directory
  --confirm                Required to execute non-dry-run migration
  --dry-run                Run preflight only without mutating state
Environment overrides:
  CPAMP_HOME         Installation root directory
  CPAMP_NATIVE_MODE  Force 'v1' or 'v2' mode
  CPAMP_BIN          Binary path
  CPAMP_RUN_DIR      Runtime directory, default: .\run
  CPAMP_LOG_DIR      Log directory, default: .\logs
  CPAMP_PID_FILE     PID file path
  CPAMP_LOG_FILE     stdout log file path
  CPAMP_ERR_LOG_FILE stderr log file path
Note:
  Prefer environment variables for runtime configuration. Windows argument
  forwarding follows Start-Process parsing and may be shell-dependent for
  complex values with spaces or quotes.
"@
}

function Resolve-NormalizedPath {
  param([string]$Path)

  try {
    return [System.IO.Path]::GetFullPath($Path)
  } catch {
    return $Path
  }
}

function Get-WellKnownSidValue {
  param([System.Security.Principal.WellKnownSidType]$Type)

  return (New-Object System.Security.Principal.SecurityIdentifier -ArgumentList $Type, $null).Value
}

function Get-IdentitySidValue {
  param([System.Security.Principal.IdentityReference]$IdentityReference)

  if ($IdentityReference -is [System.Security.Principal.SecurityIdentifier]) {
    return $IdentityReference.Value
  }

  try {
    return $IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value
  } catch {
    return $null
  }
}

function Test-ReparsePoint {
  param([string]$Path)

  if (-not (Test-Path -LiteralPath $Path)) {
    return $false
  }

  $item = Get-Item -LiteralPath $Path -Force
  return [bool]($item.Attributes -band [System.IO.FileAttributes]::ReparsePoint)
}

function Get-DirectoryAclCompat {
  param([string]$Path)

  if ([type]::GetType('System.IO.FileSystemAclExtensions, System.IO.FileSystem.AccessControl')) {
    return [System.IO.FileSystemAclExtensions]::GetAccessControl([System.IO.DirectoryInfo]::new($Path))
  }
  return [System.IO.Directory]::GetAccessControl($Path)
}

function Set-PathAclCompat {
  param(
    [string]$Path,
    [object]$Acl,
    [switch]$Directory
  )

  if ([type]::GetType('System.IO.FileSystemAclExtensions, System.IO.FileSystem.AccessControl')) {
    if ($Directory) {
      [System.IO.FileSystemAclExtensions]::SetAccessControl([System.IO.DirectoryInfo]::new($Path), $Acl)
    } else {
      [System.IO.FileSystemAclExtensions]::SetAccessControl([System.IO.FileInfo]::new($Path), $Acl)
    }
    return
  }
  if ($Directory) {
    [System.IO.Directory]::SetAccessControl($Path, $Acl)
  } else {
    [System.IO.File]::SetAccessControl($Path, $Acl)
  }
}

function Test-UnsafeWritableDirectoryAcl {
  param([string]$Path)

  $unsafeSidValues = @(
    Get-WellKnownSidValue -Type ([System.Security.Principal.WellKnownSidType]::WorldSid)
    Get-WellKnownSidValue -Type ([System.Security.Principal.WellKnownSidType]::AuthenticatedUserSid)
    Get-WellKnownSidValue -Type ([System.Security.Principal.WellKnownSidType]::BuiltinUsersSid)
  )
  $unsafeRights = [System.Security.AccessControl.FileSystemRights]'Write, WriteData, CreateFiles, AppendData, CreateDirectories, Delete, DeleteSubdirectoriesAndFiles, Modify, FullControl, ChangePermissions, TakeOwnership'
  $acl = Get-DirectoryAclCompat -Path $Path

  foreach ($rule in $acl.Access) {
    if ($rule.AccessControlType -ne [System.Security.AccessControl.AccessControlType]::Allow) {
      continue
    }

    $sidValue = Get-IdentitySidValue -IdentityReference $rule.IdentityReference
    if (-not $sidValue -or $unsafeSidValues -notcontains $sidValue) {
      continue
    }

    if (($rule.FileSystemRights -band $unsafeRights) -ne 0) {
      return $true
    }
  }

  return $false
}

function Assert-SafeRuntimeDirectory {
  param(
    [string]$Path,
    [switch]$ManageExisting
  )

  if (Test-ReparsePoint -Path $Path) {
    throw "Refusing to use reparse-point runtime directory: $Path"
  }

  $item = Get-Item -LiteralPath $Path -Force
  if (-not $item.PSIsContainer) {
    throw "Refusing to use non-directory runtime path: $Path"
  }

  if (-not $ManageExisting -and (Test-UnsafeWritableDirectoryAcl -Path $Path)) {
    throw "Refusing to use unsafe runtime directory: $Path must not be writable by Everyone, Authenticated Users, or Users."
  }
}

function Assert-SafeRuntimeFileTarget {
  param([string]$Path)

  if (-not (Test-Path -LiteralPath $Path)) {
    return
  }

  if (Test-ReparsePoint -Path $Path) {
    throw "Refusing to use reparse-point runtime file: $Path"
  }

  $item = Get-Item -LiteralPath $Path -Force
  if ($item.PSIsContainer) {
    throw "Refusing to use directory as runtime file: $Path"
  }
}

function Assert-SafeRuntimeFileParent {
  param([string]$Path)

  $parent = Split-Path -Parent $Path
  if (-not $parent -or -not (Test-Path -LiteralPath $parent)) {
    return
  }

  $manageParent = Should-ManageExistingDirectory -Path $parent
  Assert-SafeRuntimeDirectory -Path $parent -ManageExisting:$manageParent
}

function Set-PrivateAcl {
  param(
    [string]$Path,
    [switch]$Directory
  )

  if (-not (Test-Path -LiteralPath $Path)) {
    return
  }

  $inheritFlags = if ($Directory) {
    [System.Security.AccessControl.InheritanceFlags]'ContainerInherit, ObjectInherit'
  } else {
    [System.Security.AccessControl.InheritanceFlags]::None
  }

  $acl = if ($Directory) {
    New-Object System.Security.AccessControl.DirectorySecurity
  } else {
    New-Object System.Security.AccessControl.FileSecurity
  }

  $acl.SetOwner($CurrentUserSid)
  $acl.SetAccessRuleProtection($true, $false)
  $rule = New-Object System.Security.AccessControl.FileSystemAccessRule(
    $CurrentUserSid,
    [System.Security.AccessControl.FileSystemRights]::FullControl,
    $inheritFlags,
    [System.Security.AccessControl.PropagationFlags]::None,
    [System.Security.AccessControl.AccessControlType]::Allow
  )
  [void]$acl.AddAccessRule($rule)
  Set-PathAclCompat -Path $Path -Acl $acl -Directory:$Directory
}

function Ensure-PrivateDirectory {
  param(
    [string]$Path,
    [switch]$ManageExisting,
    [switch]$DeferExistingAcl
  )

  if (-not $Path) {
    return
  }

  if (Test-Path -LiteralPath $Path) {
    Assert-SafeRuntimeDirectory -Path $Path -ManageExisting:$ManageExisting
    if ($ManageExisting -and -not $DeferExistingAcl) {
      Set-PrivateAcl -Path $Path -Directory
    }
    return
  }

  New-Item -ItemType Directory -Force -Path $Path | Out-Null
  Set-PrivateAcl -Path $Path -Directory
}

function Should-ManageExistingDirectory {
  param([string]$Path)

  if (-not $Path) {
    return $false
  }

  $normalizedPath = Resolve-NormalizedPath $Path
  if ($RunDirIsDefault -and $normalizedPath -ieq (Resolve-NormalizedPath $RunDir)) {
    return $true
  }
  if ($LogDirIsDefault -and $normalizedPath -ieq (Resolve-NormalizedPath $LogDir)) {
    return $true
  }
  if ($DataDirIsDefault -and $normalizedPath -ieq (Resolve-NormalizedPath $DataDir)) {
    return $true
  }

  return $false
}

function Prepare-PrivateFile {
  param(
    [string]$Path,
    [switch]$DeferExistingDirAcl,
    [switch]$DeferExistingAcl
  )

  Assert-SafeRuntimeFileTarget -Path $Path
  $parent = Split-Path -Parent $Path
  if ($parent) {
    $manageParent = Should-ManageExistingDirectory -Path $parent
    Ensure-PrivateDirectory -Path $parent -ManageExisting:$manageParent -DeferExistingAcl:$DeferExistingDirAcl
  }
  Assert-SafeRuntimeFileTarget -Path $Path

  $existed = Test-Path -LiteralPath $Path
  if (-not $existed) {
    New-Item -ItemType File -Force -Path $Path | Out-Null
    Set-PrivateAcl -Path $Path
    return
  }

  if (-not $DeferExistingAcl) {
    Set-PrivateAcl -Path $Path
  }
}

function Get-ProcessSnapshot {
  param([int]$ProcessId)

  try {
    $process = Get-Process -Id $ProcessId -ErrorAction Stop
  } catch {
    return $null
  }

  $startTimeUtc = $null
  try {
    $startTimeUtc = $process.StartTime.ToUniversalTime().ToString('o', [System.Globalization.CultureInfo]::InvariantCulture)
  } catch {
  }

  $cimProcess = $null
  try {
    $cimProcess = Get-CimInstance Win32_Process -Filter "ProcessId = $ProcessId" -ErrorAction Stop
  } catch {
  }

  $binaryPath = $null
  if ($cimProcess -and $cimProcess.ExecutablePath) {
    $binaryPath = Resolve-NormalizedPath $cimProcess.ExecutablePath
  } else {
    try {
      $binaryPath = Resolve-NormalizedPath $process.MainModule.FileName
    } catch {
    }
  }

  $commandLine = $null
  if ($cimProcess -and $cimProcess.CommandLine) {
    $commandLine = $cimProcess.CommandLine.Trim()
  }

  [pscustomobject]@{
    Pid          = $process.Id
    StartTimeUtc = $startTimeUtc
    BinaryPath   = $binaryPath
    CommandLine  = $commandLine
    Process      = $process
  }
}

function Read-Utf8TextNoBom {
  param([string]$Path)

  if (-not $Path -or -not (Test-Path -LiteralPath $Path)) {
    return $null
  }
  return [System.IO.File]::ReadAllText($Path, [System.Text.UTF8Encoding]::new($false))
}

function Format-UtcRoundTripTimestamp {
  param($Value)

  if ($null -eq $Value) {
    return ''
  }
  if ($Value -is [datetime]) {
    return $Value.ToUniversalTime().ToString('o', [System.Globalization.CultureInfo]::InvariantCulture)
  }
  if ($Value -is [datetimeoffset]) {
    return $Value.UtcDateTime.ToString('o', [System.Globalization.CultureInfo]::InvariantCulture)
  }
  $rawText = ([string]$Value).Trim()
  if (-not $rawText) {
    return ''
  }
  $dto = [datetimeoffset]::MinValue
  if ([datetimeoffset]::TryParse(
    $rawText,
    [System.Globalization.CultureInfo]::InvariantCulture,
    [System.Globalization.DateTimeStyles]::RoundtripKind,
    [ref]$dto
  )) {
    return $dto.UtcDateTime.ToString('o', [System.Globalization.CultureInfo]::InvariantCulture)
  }
  return $rawText
}

function Read-PidRecord {
  param([string]$TargetPidFile = $PidFile)

  if (-not (Test-Path -LiteralPath $TargetPidFile)) {
    return $null
  }

  Assert-SafeRuntimeFileTarget -Path $TargetPidFile
  Assert-SafeRuntimeFileParent -Path $TargetPidFile

  $rawContent = Read-Utf8TextNoBom -Path $TargetPidFile
  $raw = if ($null -ne $rawContent) { $rawContent.Trim() } else { '' }
  if (-not $raw) {
    return [pscustomobject]@{ Format = 'invalid' }
  }

  if ($raw -match '^\d+$') {
    return [pscustomobject]@{
      Format = 'legacy'
      Pid = [int]$raw
    }
  }

  try {
    $record = $raw | ConvertFrom-Json -ErrorAction Stop
  } catch {
    return [pscustomobject]@{ Format = 'invalid' }
  }

  $pidValue = 0
  if (-not [int]::TryParse([string]$record.pid, [ref]$pidValue)) {
    return [pscustomobject]@{ Format = 'invalid' }
  }

  $genValue = ''
  if ($record.PSObject.Properties['generation'] -and $record.generation) {
    $genValue = [string]$record.generation
  }

  [pscustomobject]@{
    Format       = 'metadata'
    Pid          = $pidValue
    Generation   = $genValue
    StartTimeUtc = Format-UtcRoundTripTimestamp -Value $record.startTimeUtc
    BinaryPath   = [string]$record.binaryPath
    CommandLine  = [string]$record.commandLine
  }
}

function Get-PidRecordState {
  param([string]$TargetPidFile = $PidFile)

  if (-not (Test-Path -LiteralPath $TargetPidFile)) {
    return [pscustomobject]@{ State = 'missing' }
  }

  $record = Read-PidRecord -TargetPidFile $TargetPidFile
  if (-not $record -or $record.Format -eq 'invalid') {
    return [pscustomobject]@{ State = 'invalid'; Record = $record }
  }

  $snapshot = Get-ProcessSnapshot -ProcessId $record.Pid
  if (-not $snapshot) {
    return [pscustomobject]@{ State = 'stale'; Record = $record }
  }

  if ($record.Format -ne 'metadata' -or -not $record.StartTimeUtc) {
    return [pscustomobject]@{ State = 'conflict'; Record = $record; Snapshot = $snapshot }
  }

  if (-not $snapshot.StartTimeUtc -or $snapshot.StartTimeUtc -ne $record.StartTimeUtc) {
    return [pscustomobject]@{ State = 'conflict'; Record = $record; Snapshot = $snapshot }
  }

  if ($record.BinaryPath -and $snapshot.BinaryPath) {
    if ((Resolve-NormalizedPath $snapshot.BinaryPath) -ieq (Resolve-NormalizedPath $record.BinaryPath)) {
      return [pscustomobject]@{ State = 'active'; Record = $record; Snapshot = $snapshot }
    }

    return [pscustomobject]@{ State = 'conflict'; Record = $record; Snapshot = $snapshot }
  }

  if ($record.CommandLine -and $snapshot.CommandLine -and $record.CommandLine -eq $snapshot.CommandLine) {
    return [pscustomobject]@{ State = 'active'; Record = $record; Snapshot = $snapshot }
  }

  return [pscustomobject]@{ State = 'conflict'; Record = $record; Snapshot = $snapshot }
}

function Write-PidRecord {
  param(
    [int]$ProcessId,
    [string]$Generation = ''
  )

  $snapshot = Get-ProcessSnapshot -ProcessId $ProcessId
  if (-not $snapshot -or -not $snapshot.StartTimeUtc -or (-not $snapshot.BinaryPath -and -not $snapshot.CommandLine)) {
    return $false
  }

  $tmpFile = "${PidFile}.tmp.$PID"
  $record = [ordered]@{
    pid          = $snapshot.Pid
    startTimeUtc = $snapshot.StartTimeUtc
    binaryPath   = $snapshot.BinaryPath
    commandLine  = $snapshot.CommandLine
  }
  if ($Generation -and $Generation.Trim()) {
    $record['generation'] = $Generation.Trim()
  }
  $record = [pscustomobject]$record
  Prepare-PrivateFile -Path $tmpFile
  $jsonText = $record | ConvertTo-Json -Compress
  [System.IO.File]::WriteAllText($tmpFile, $jsonText, [System.Text.UTF8Encoding]::new($false))
  Set-PrivateAcl -Path $tmpFile
  Move-Item -LiteralPath $tmpFile -Destination $PidFile -Force
  Set-PrivateAcl -Path $PidFile
  return $true
}

function Get-CurrentPowerShellPath {
  try {
    $currentProcess = Get-Process -Id $PID -ErrorAction Stop
    if ($currentProcess.Path) {
      return $currentProcess.Path
    }
  } catch {
  }

  $candidate = Join-Path $PSHOME 'powershell.exe'
  if (Test-Path -LiteralPath $candidate) {
    return $candidate
  }

  return 'powershell.exe'
}

function Start-DetachedProcess {
  param(
    [string[]]$AppArgs,
    [string]$ExecutablePath = $Binary,
    [string]$WorkingDir = $ScriptDir,
    [switch]$DeferExistingDirAcl
  )
  $launchBase = "${PidFile}.launch.$PID"
  $configFile = "${launchBase}.json"
  $resultFile = "${launchBase}.result.json"
  $launcherScript = "${launchBase}.ps1"
  $powerShellPath = Get-CurrentPowerShellPath

  $launcher = @'
$ErrorActionPreference = 'Stop'

try {
  $config = Get-Content -LiteralPath $args[0] -Raw | ConvertFrom-Json -ErrorAction Stop
  $arguments = @()
  if ($null -ne $config.arguments) {
    if ($config.arguments -is [array]) {
      $arguments = @($config.arguments)
    } else {
      $arguments = @($config.arguments)
    }
  }

  $startInfo = @{
    FilePath               = [string]$config.binary
    WorkingDirectory       = [string]$config.workingDirectory
    RedirectStandardOutput = [string]$config.logFile
    RedirectStandardError  = [string]$config.errLogFile
    WindowStyle            = 'Hidden'
    PassThru               = $true
  }
  if ($arguments.Count -gt 0) {
    $startInfo.ArgumentList = [string[]]$arguments
  }

  $process = Start-Process @startInfo
  [pscustomobject]@{ pid = $process.Id } |
    ConvertTo-Json -Compress |
    Set-Content -LiteralPath ([string]$config.resultFile)
} catch {
  [pscustomobject]@{ error = $_.Exception.Message } |
    ConvertTo-Json -Compress |
    Set-Content -LiteralPath ([string]$config.resultFile)
  exit 1
}
'@

  $config = [pscustomobject]@{
    binary           = $ExecutablePath
    workingDirectory = $WorkingDir
    arguments        = @($AppArgs)
    logFile          = $LogFile
    errLogFile       = $ErrLogFile
    resultFile       = $resultFile
  }

  Prepare-PrivateFile -Path $configFile -DeferExistingDirAcl:$DeferExistingDirAcl
  Prepare-PrivateFile -Path $launcherScript -DeferExistingDirAcl:$DeferExistingDirAcl
  $config | ConvertTo-Json -Compress | Set-Content -LiteralPath $configFile
  Set-PrivateAcl -Path $configFile
  Set-Content -LiteralPath $launcherScript -Value $launcher
  Set-PrivateAcl -Path $launcherScript

  $launcherProcess = Start-Process -FilePath $powerShellPath -ArgumentList @(
    '-NoProfile',
    '-ExecutionPolicy',
    'Bypass',
    '-File',
    $launcherScript,
    $configFile
  ) -WindowStyle Hidden -PassThru

  $deadline = (Get-Date).AddSeconds(10)
  while (-not (Test-Path -LiteralPath $resultFile)) {
    if ($launcherProcess.HasExited -and -not (Test-Path -LiteralPath $resultFile)) {
      throw "$AppName failed to launch. Launcher exited with code $($launcherProcess.ExitCode)."
    }

    if ((Get-Date) -ge $deadline) {
      Stop-Process -Id $launcherProcess.Id -ErrorAction SilentlyContinue
      throw "$AppName failed to launch within 10 seconds."
    }

    Start-Sleep -Milliseconds 100
  }

  $result = Get-Content -LiteralPath $resultFile -Raw | ConvertFrom-Json -ErrorAction Stop
  if ($result.error) {
    throw "$AppName failed to launch: $($result.error)"
  }

  $processId = 0
  if (-not [int]::TryParse([string]$result.pid, [ref]$processId)) {
    throw "$AppName failed to launch: launcher did not return a valid PID."
  }

  Remove-Item -LiteralPath $configFile, $resultFile, $launcherScript -Force -ErrorAction SilentlyContinue
  return $processId
}

function Prepare-RuntimePaths {
  param([switch]$DeferExistingAcl)

  Ensure-PrivateDirectory -Path $RunDir -ManageExisting:(Should-ManageExistingDirectory -Path $RunDir) -DeferExistingAcl:$DeferExistingAcl
  Ensure-PrivateDirectory -Path $LogDir -ManageExisting:(Should-ManageExistingDirectory -Path $LogDir) -DeferExistingAcl:$DeferExistingAcl
  Ensure-PrivateDirectory -Path $DataDir -ManageExisting:(Should-ManageExistingDirectory -Path $DataDir) -DeferExistingAcl:$DeferExistingAcl
  Prepare-PrivateFile -Path $LogFile -DeferExistingDirAcl:$DeferExistingAcl -DeferExistingAcl:$DeferExistingAcl
  Prepare-PrivateFile -Path $ErrLogFile -DeferExistingDirAcl:$DeferExistingAcl -DeferExistingAcl:$DeferExistingAcl
}

function Normalize-V2DirectoryPath {
  param([string]$Path)

  if (-not $Path -or -not $Path.Trim()) {
    return $null
  }
  $norm = Resolve-NormalizedPath $Path.Trim()
  while ($norm.Length -gt 1 -and ($norm.EndsWith('\') -or $norm.EndsWith('/'))) {
    if ($norm.Length -eq 3 -and $norm[1] -eq ':') {
      break
    }
    $norm = $norm.Substring(0, $norm.Length - 1)
  }
  return $norm
}

function Resolve-V2RuntimePath {
  param([string]$Path)

  if (-not $Path -or -not $Path.Trim()) {
    return $null
  }
  $trimmed = $Path.Trim()
  if (-not [System.IO.Path]::IsPathRooted($trimmed) -and $HomeDir) {
    return Resolve-NormalizedPath (Join-Path $HomeDir $trimmed)
  }
  return Resolve-NormalizedPath $trimmed
}

function Get-LexicalWindowsCleanPath {
  param([string]$Path)

  if (-not $Path -or -not $Path.Trim()) {
    return '.'
  }
  $norm = $Path.Trim().Replace('/', '\')
  if ([System.IO.Path]::IsPathRooted($norm)) {
    return Normalize-V2DirectoryPath -Path $norm
  }
  $parts = New-Object System.Collections.Generic.List[string]
  foreach ($seg in ($norm -split '\\+')) {
    if (-not $seg -or $seg -eq '.') {
      continue
    }
    if ($seg -eq '..') {
      if ($parts.Count -gt 0 -and $parts[$parts.Count - 1] -ne '..') {
        $parts.RemoveAt($parts.Count - 1)
      } else {
        $parts.Add('..')
      }
      continue
    }
    $parts.Add($seg)
  }
  if ($parts.Count -eq 0) {
    return '.'
  }
  return ($parts.ToArray() -join '\')
}

function Get-LexicalWindowsParentPath {
  param([string]$Path)

  $clean = Get-LexicalWindowsCleanPath -Path $Path
  if ([System.IO.Path]::IsPathRooted($clean)) {
    $parent = Split-Path -Parent $clean
    if (-not $parent) {
      return $clean
    }
    return Normalize-V2DirectoryPath -Path $parent
  }
  if ($clean -eq '.') {
    return '.'
  }
  $idx = $clean.LastIndexOf('\')
  if ($idx -lt 0) {
    return '.'
  }
  return $clean.Substring(0, $idx)
}

function Test-PathSameOrDescendant {
  param(
    [string]$Candidate,
    [string]$Ancestor
  )

  $normCand = Normalize-V2DirectoryPath -Path $Candidate
  $normAnc = Normalize-V2DirectoryPath -Path $Ancestor
  if (-not $normCand -or -not $normAnc) {
    return $false
  }
  if ($normCand -ieq $normAnc) {
    return $true
  }
  $prefix = if ($normAnc.EndsWith('\')) { $normAnc } else { "$normAnc\" }
  return $normCand.StartsWith($prefix, [System.StringComparison]::OrdinalIgnoreCase)
}

function Assert-NoReparsePointAncestors {
  param([string]$Path)

  $cur = Normalize-V2DirectoryPath -Path $Path
  while ($cur) {
    if (Test-Path -LiteralPath $cur) {
      if (Test-ReparsePoint -Path $cur) {
        throw "Refusing to use reparse-point runtime path: $cur"
      }
      $item = Get-Item -LiteralPath $cur -Force
      if (-not $item.PSIsContainer) {
        throw "Refusing to use non-directory runtime path: $cur"
      }
    }
    $parent = Split-Path -Parent $cur
    if (-not $parent -or $parent -ieq $cur) {
      break
    }
    $cur = Normalize-V2DirectoryPath -Path $parent
  }
}

function Get-V2SharedAssetDirectories {
  $dirs = New-Object System.Collections.Generic.List[string]
  $seen = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)

  $addDir = {
    param([string]$Candidate)
    $norm = Normalize-V2DirectoryPath -Path $Candidate
    if ($norm -and $seen.Add($norm)) {
      $dirs.Add($norm)
    }
  }

  & $addDir $RunDir
  & $addDir $DataDir
  & $addDir $LogDir
  if ($PidFile) {
    & $addDir (Split-Path -Parent (Resolve-NormalizedPath $PidFile))
  }
  if ($LogFile) {
    & $addDir (Split-Path -Parent (Resolve-NormalizedPath $LogFile))
  }
  if ($ErrLogFile) {
    & $addDir (Split-Path -Parent (Resolve-NormalizedPath $ErrLogFile))
  }
  if ($env:CPAMP_RUNTIME_TOKEN_FILE -and $env:CPAMP_RUNTIME_TOKEN_FILE.Trim()) {
    $tokPath = Resolve-V2RuntimePath -Path $env:CPAMP_RUNTIME_TOKEN_FILE
    if ($tokPath) {
      & $addDir (Split-Path -Parent $tokPath)
    }
  }

  $runtimeRoot = $null
  $supervisorDir = $null
  if ($env:CPAMP_RUNTIME_JOURNAL_PATH -and $env:CPAMP_RUNTIME_JOURNAL_PATH.Trim()) {
    $journalClean = Get-LexicalWindowsCleanPath -Path $env:CPAMP_RUNTIME_JOURNAL_PATH
    $supLexical = Get-LexicalWindowsParentPath -Path $journalClean
    $rtLexical = Get-LexicalWindowsParentPath -Path $supLexical
    $supervisorDir = Resolve-V2RuntimePath -Path $supLexical
    $runtimeRoot = Resolve-V2RuntimePath -Path $rtLexical
  } else {
    if ($env:CPAMP_RUNTIME_DATA_DIR -and $env:CPAMP_RUNTIME_DATA_DIR.Trim()) {
      $runtimeRoot = Resolve-V2RuntimePath -Path $env:CPAMP_RUNTIME_DATA_DIR
    } elseif ($DataDir) {
      $runtimeRoot = Join-Path $DataDir 'runtime'
    }
    if ($runtimeRoot) {
      $supervisorDir = Join-Path $runtimeRoot 'supervisor'
    }
  }

  if ($runtimeRoot) {
    & $addDir $runtimeRoot
    & $addDir (Join-Path $runtimeRoot 'gateway')
  }
  if ($supervisorDir) {
    & $addDir $supervisorDir
  }

  $dirs.Sort([System.StringComparer]::OrdinalIgnoreCase)
  return $dirs.ToArray()
}

function Get-V2InstanceLockPaths {
  $lockPaths = New-Object System.Collections.Generic.List[string]
  $seen = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)

  $addLockPath = {
    param([string]$LockFilePath)
    if (-not $LockFilePath) {
      return
    }
    $norm = Resolve-NormalizedPath $LockFilePath
    if ($seen.Add($norm)) {
      $lockPaths.Add($norm)
    }
  }

  if ($RunDir) {
    & $addLockPath (Join-Path $RunDir 'launcher.lock')
  }
  if ($DataDir) {
    & $addLockPath (Join-Path $DataDir '.cpamp-data.lock')
  }
  foreach ($dir in @(Get-V2SharedAssetDirectories)) {
    if ($dir) {
      & $addLockPath (Join-Path $dir '.cpamp-dir.lock')
    }
  }

  $lockPaths.Sort([System.StringComparer]::OrdinalIgnoreCase)
  return $lockPaths.ToArray()
}

function Assert-NoActiveV2InstanceLocks {
  foreach ($lockPath in @(Get-V2InstanceLockPaths)) {
    if (-not $lockPath -or -not (Test-Path -LiteralPath $lockPath)) {
      continue
    }
    Assert-SafeRuntimeFileTarget -Path $lockPath
    $stream = $null
    try {
      $stream = [System.IO.File]::Open(
        $lockPath,
        [System.IO.FileMode]::Open,
        [System.IO.FileAccess]::ReadWrite,
        [System.IO.FileShare]::None
      )
    } catch [System.IO.FileNotFoundException], [System.IO.DirectoryNotFoundException] {
      continue
    } catch [System.IO.IOException] {
      throw "Refusing to start: another CPAMP instance currently holds $lockPath"
    } catch [System.UnauthorizedAccessException] {
      throw "Refusing to start: cannot verify or another principal holds $lockPath"
    } finally {
      if ($null -ne $stream) {
        $stream.Dispose()
      }
    }
  }
}

function Test-AnyV2InstanceLockHeld {
  foreach ($lockPath in @(Get-V2InstanceLockPaths)) {
    if (-not $lockPath -or -not (Test-Path -LiteralPath $lockPath)) {
      continue
    }
    if (Test-ReparsePoint -Path $lockPath) {
      return $true
    }
    $stream = $null
    try {
      $stream = [System.IO.File]::Open(
        $lockPath,
        [System.IO.FileMode]::Open,
        [System.IO.FileAccess]::ReadWrite,
        [System.IO.FileShare]::None
      )
    } catch [System.IO.FileNotFoundException], [System.IO.DirectoryNotFoundException] {
      continue
    } catch [System.IO.IOException] {
      return $true
    } catch [System.UnauthorizedAccessException] {
      return $true
    } finally {
      if ($null -ne $stream) {
        $stream.Dispose()
      }
    }
  }
  return $false
}

function Try-AcquireV2InstanceLocks {
  param([switch]$IncludeCtlLocks)

  $lockPaths = New-Object System.Collections.Generic.List[string]
  $seen = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)

  if ($IncludeCtlLocks) {
    foreach ($dir in @(Get-V2SharedAssetDirectories)) {
      if (-not $dir -or -not (Test-Path -LiteralPath $dir)) {
        continue
      }
      $ctlLockPath = Resolve-NormalizedPath (Join-Path $dir '.cpamp-ctl-start.lock')
      if ($seen.Add($ctlLockPath)) {
        $lockPaths.Add($ctlLockPath)
      }
    }
  }
  foreach ($lockPath in @(Get-V2InstanceLockPaths)) {
    if (-not $lockPath) {
      continue
    }
    $parentDir = Split-Path -Path $lockPath -Parent
    if (-not $parentDir -or -not (Test-Path -LiteralPath $parentDir)) {
      continue
    }
    $normalized = Resolve-NormalizedPath $lockPath
    if ($seen.Add($normalized)) {
      $lockPaths.Add($normalized)
    }
  }
  $lockPaths.Sort([System.StringComparer]::OrdinalIgnoreCase)

  $acquired = New-Object System.Collections.Generic.List[System.IO.FileStream]
  try {
    foreach ($path in $lockPaths) {
      $parentDir = Split-Path -Path $path -Parent
      Assert-NoReparsePointAncestors -Path $parentDir
      if ((Test-Path -LiteralPath $path) -and (Test-ReparsePoint -Path $path)) {
        Release-V2Locks -Locks $acquired.ToArray()
        return $null
      }
      $stream = [System.IO.File]::Open(
        $path,
        [System.IO.FileMode]::OpenOrCreate,
        [System.IO.FileAccess]::ReadWrite,
        [System.IO.FileShare]::None
      )
      $acquired.Add($stream)
    }
    return [pscustomobject]@{
      Acquired = $true
      Locks    = $acquired.ToArray()
    }
  } catch {
    Release-V2Locks -Locks $acquired.ToArray()
    return $null
  }
}

function Test-AnyV2CtlStartLockHeld {
  foreach ($dir in @(Get-V2SharedAssetDirectories)) {
    if (-not $dir -or -not (Test-Path -LiteralPath $dir)) {
      continue
    }
    $ctlLockPath = Resolve-NormalizedPath (Join-Path $dir '.cpamp-ctl-start.lock')
    if (-not (Test-Path -LiteralPath $ctlLockPath)) {
      continue
    }
    if (Test-ReparsePoint -Path $ctlLockPath) {
      return $true
    }
    $stream = $null
    try {
      $stream = [System.IO.File]::Open(
        $ctlLockPath,
        [System.IO.FileMode]::Open,
        [System.IO.FileAccess]::ReadWrite,
        [System.IO.FileShare]::None
      )
    } catch [System.IO.FileNotFoundException], [System.IO.DirectoryNotFoundException] {
      continue
    } catch [System.IO.IOException] {
      return $true
    } catch [System.UnauthorizedAccessException] {
      return $true
    } finally {
      if ($null -ne $stream) {
        $stream.Dispose()
      }
    }
  }
  return $false
}

function Try-AcquireV2CtlStartLocks {
  $lockPaths = New-Object System.Collections.Generic.List[string]
  $seen = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
  foreach ($dir in @(Get-V2SharedAssetDirectories)) {
    if (-not $dir -or -not (Test-Path -LiteralPath $dir)) {
      continue
    }
    $ctlLockPath = Resolve-NormalizedPath (Join-Path $dir '.cpamp-ctl-start.lock')
    if ($seen.Add($ctlLockPath)) {
      $lockPaths.Add($ctlLockPath)
    }
  }
  $lockPaths.Sort([System.StringComparer]::OrdinalIgnoreCase)

  $acquired = New-Object System.Collections.Generic.List[System.IO.FileStream]
  try {
    foreach ($path in $lockPaths) {
      $parentDir = Split-Path -Path $path -Parent
      Assert-NoReparsePointAncestors -Path $parentDir
      if ((Test-Path -LiteralPath $path) -and (Test-ReparsePoint -Path $path)) {
        Release-V2Locks -Locks $acquired.ToArray()
        return $null
      }
      $stream = [System.IO.File]::Open(
        $path,
        [System.IO.FileMode]::OpenOrCreate,
        [System.IO.FileAccess]::ReadWrite,
        [System.IO.FileShare]::None
      )
      $acquired.Add($stream)
    }
    return [pscustomobject]@{
      Acquired = $true
      Locks    = $acquired.ToArray()
    }
  } catch {
    Release-V2Locks -Locks $acquired.ToArray()
    return $null
  }
}

function Wait-AcquireV2InstanceLocks {
  param(
    [switch]$IncludeCtlLocks,
    [int]$TimeoutSec = 10
  )

  $deadline = (Get-Date).AddSeconds($TimeoutSec)
  while ($true) {
    $acquired = Try-AcquireV2InstanceLocks -IncludeCtlLocks:$IncludeCtlLocks
    if ($null -ne $acquired) {
      return $acquired
    }
    if ((Get-Date) -ge $deadline) {
      return $null
    }
    Start-Sleep -Milliseconds 100
  }
}

function Release-V2Locks {
  param([object[]]$Locks)

  if (-not $Locks) {
    return
  }
  for ($i = $Locks.Count - 1; $i -ge 0; $i--) {
    $stream = $Locks[$i]
    if ($null -ne $stream) {
      try {
        $stream.Dispose()
      } catch {
      }
    }
  }
}

function Acquire-V2CtlStartLocks {
  # Non-destructive check first so contending against an active Go launcher
  # performs zero directory or file creations.
  Assert-NoActiveV2InstanceLocks

  $sortedLockPaths = New-Object System.Collections.Generic.List[string]
  $lockToDir = New-Object 'System.Collections.Generic.Dictionary[string,string]' ([System.StringComparer]::OrdinalIgnoreCase)
  $preExistingDirs = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
  foreach ($dir in @(Get-V2SharedAssetDirectories)) {
    if (-not $dir) {
      continue
    }
    if (Test-Path -LiteralPath $dir) {
      [void]$preExistingDirs.Add($dir)
    }
    $ctlLockPath = Resolve-NormalizedPath (Join-Path $dir '.cpamp-ctl-start.lock')
    if (-not $lockToDir.ContainsKey($ctlLockPath)) {
      $lockToDir[$ctlLockPath] = $dir
      $sortedLockPaths.Add($ctlLockPath)
    }
  }
  $sortedLockPaths.Sort([System.StringComparer]::OrdinalIgnoreCase)

  $newlyCreatedDirs = New-Object System.Collections.Generic.List[string]
  $acquiredLocks = New-Object System.Collections.Generic.List[System.IO.FileStream]
  try {
    foreach ($ctlLockPath in $sortedLockPaths) {
      $dir = $lockToDir[$ctlLockPath]
      Assert-NoReparsePointAncestors -Path $dir
      if ($preExistingDirs.Contains($dir)) {
        $isManaged = (Should-ManageExistingDirectory -Path $dir) -or (
          $DataDirIsDefault -and (Test-PathSameOrDescendant -Candidate $dir -Ancestor $DataDir)
        )
        Assert-SafeRuntimeDirectory -Path $dir -ManageExisting:$isManaged
      } else {
        if (-not (Test-Path -LiteralPath $dir)) {
          New-Item -ItemType Directory -Force -Path $dir | Out-Null
        }
        Assert-NoReparsePointAncestors -Path $dir
        $newlyCreatedDirs.Add($dir)
      }
      Assert-SafeRuntimeFileTarget -Path $ctlLockPath
      try {
        $stream = [System.IO.File]::Open(
          $ctlLockPath,
          [System.IO.FileMode]::OpenOrCreate,
          [System.IO.FileAccess]::ReadWrite,
          [System.IO.FileShare]::None
        )
      } catch [System.IO.IOException] {
        throw "Refusing to start: another cpampctl start currently holds $ctlLockPath"
      } catch [System.UnauthorizedAccessException] {
        throw "Refusing to start: cannot verify or another principal holds $ctlLockPath"
      }
      $acquiredLocks.Add($stream)
    }

    # Re-verify Go instance locks while holding every .cpamp-ctl-start.lock to
    # close the probe-to-lock window against direct cpamp-launcher.exe startups.
    Assert-NoActiveV2InstanceLocks

    # Apply private ACLs only to directories newly created during this startup
    # after lock ownership is established, leaving pre-existing directories
    # untouched on contention while preventing inherited-ACE self-rejection.
    foreach ($newDir in $newlyCreatedDirs) {
      Assert-NoReparsePointAncestors -Path $newDir
      Set-PrivateAcl -Path $newDir -Directory
    }
    return $acquiredLocks.ToArray()
  } catch {
    Release-V2Locks -Locks $acquiredLocks.ToArray()
    throw
  }
}

function Test-V2Mode {
  if ($env:CPAMP_NATIVE_MODE -eq 'v1') {
    return $false
  }
  if ($env:CPAMP_NATIVE_MODE -eq 'v2') {
    return $true
  }
  return (
    (Test-Path -LiteralPath $V2LauncherBin) -and
    (Test-Path -LiteralPath $V2ManagerBin) -and
    (Test-Path -LiteralPath $V2IngressBin) -and
    (Test-Path -LiteralPath $V2SupervisorBin)
  )
}

function Read-SimplePidFile {
  param([string]$Path)

  if (-not (Test-Path -LiteralPath $Path)) {
    return $null
  }

  $raw = $null
  try {
    $raw = Read-Utf8TextNoBom -Path $Path
  } catch {
  }
  if ($null -eq $raw -or -not $raw.Trim()) {
    return $null
  }
  $trimmed = $raw.Trim()
  $parsed = 0
  if ([int]::TryParse($trimmed, [ref]$parsed)) {
    return $parsed
  }
  try {
    $obj = $trimmed | ConvertFrom-Json -ErrorAction Stop
    if ($obj.pid -and [int]::TryParse([string]$obj.pid, [ref]$parsed)) {
      return $parsed
    }
  } catch {
  }
  return $null
}

function Try-CreateV2StopIntent {
  param(
    [string]$Path,
    [string]$StopId
  )

  Assert-SafeRuntimeFileTarget -Path $Path
  $parent = Split-Path -Path $Path -Parent
  if ($parent -and -not (Test-Path -LiteralPath $parent)) {
    Ensure-PrivateDirectory -Path $parent
  }
  $body = if ($StopId) { "stop`nstop_id=$StopId`n" } else { "stop`n" }
  $bytes = [System.Text.UTF8Encoding]::new($false).GetBytes($body)
  $stream = $null
  try {
    $stream = [System.IO.File]::Open(
      $Path,
      [System.IO.FileMode]::CreateNew,
      [System.IO.FileAccess]::Write,
      [System.IO.FileShare]::None
    )
    $stream.Write($bytes, 0, $bytes.Length)
    $stream.Flush()
  } catch [System.IO.IOException] {
    if (Test-Path -LiteralPath $Path) {
      return $false
    }
    throw
  } finally {
    if ($null -ne $stream) {
      $stream.Dispose()
    }
  }
  try {
    Set-PrivateAcl -Path $Path
  } catch {
    try {
      Remove-V2StopIntentStrict -Path $Path -ExpectedStopId $StopId -MaxAttempts 2
    } catch {
    }
    throw
  }
  return $true
}

function Read-V2StopIntent {
  param([string]$Path)

  if (-not $Path -or -not (Test-Path -LiteralPath $Path)) {
    return [pscustomobject]@{ Exists = $false; Readable = $true; StopId = '' }
  }
  if (Test-ReparsePoint -Path $Path) {
    return [pscustomobject]@{ Exists = $true; Readable = $false; StopId = '' }
  }
  $raw = $null
  try {
    $raw = Read-Utf8TextNoBom -Path $Path
  } catch {
    return [pscustomobject]@{ Exists = $true; Readable = $false; StopId = '' }
  }
  $stopId = ''
  if ($raw) {
    foreach ($line in ($raw -split "`r?`n")) {
      $trimmed = $line.Trim()
      if ($trimmed.StartsWith('stop_id=')) {
        $stopId = $trimmed.Substring(8).Trim()
        break
      }
    }
  }
  return [pscustomobject]@{ Exists = $true; Readable = $true; StopId = $stopId }
}

function Initialize-V2NativeStopIntentHelper {
  if ('CpampNativeStopIntentHelper' -as [type]) {
    return
  }
  Add-Type -TypeDefinition @'
using System;
using System.IO;
using System.Runtime.InteropServices;
using System.Text;
using Microsoft.Win32.SafeHandles;

public static class CpampNativeStopIntentHelper {
    private const uint GENERIC_READ = 0x80000000u;
    private const uint DELETE = 0x00010000u;
    private const uint OPEN_EXISTING = 3u;
    private const uint FILE_ATTRIBUTE_NORMAL = 0x00000080u;
    private const uint FILE_ATTRIBUTE_DIRECTORY = 0x00000010u;
    private const uint FILE_ATTRIBUTE_REPARSE_POINT = 0x00000400u;
    private const uint FILE_FLAG_OPEN_REPARSE_POINT = 0x00200000u;
    private const uint FILE_FLAG_BACKUP_SEMANTICS = 0x02000000u;
    private const int FILE_DISPOSITION_INFO_CLASS = 4;
    private const int ERROR_FILE_NOT_FOUND = 2;
    private const int ERROR_PATH_NOT_FOUND = 3;
    private const int MAX_STOP_BYTES = 65536;

    [StructLayout(LayoutKind.Sequential)]
    private struct BY_HANDLE_FILE_INFORMATION {
        public uint FileAttributes;
        public uint CreationTimeLow;
        public uint CreationTimeHigh;
        public uint LastAccessTimeLow;
        public uint LastAccessTimeHigh;
        public uint LastWriteTimeLow;
        public uint LastWriteTimeHigh;
        public uint VolumeSerialNumber;
        public uint FileSizeHigh;
        public uint FileSizeLow;
        public uint NumberOfLinks;
        public uint FileIndexHigh;
        public uint FileIndexLow;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct FILE_DISPOSITION_INFO {
        public byte DeleteFile;
    }

    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern SafeFileHandle CreateFileW(
        string lpFileName,
        uint dwDesiredAccess,
        uint dwShareMode,
        IntPtr lpSecurityAttributes,
        uint dwCreationDisposition,
        uint dwFlagsAndAttributes,
        IntPtr hTemplateFile);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool GetFileInformationByHandle(
        SafeFileHandle hFile,
        out BY_HANDLE_FILE_INFORMATION lpFileInformation);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool ReadFile(
        SafeFileHandle hFile,
        byte[] lpBuffer,
        uint nNumberOfBytesToRead,
        out uint lpNumberOfBytesRead,
        IntPtr lpOverlapped);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool SetFileInformationByHandle(
        SafeFileHandle hFile,
        int fileInformationClass,
        ref FILE_DISPOSITION_INFO lpFileInformation,
        uint dwBufferSize);

    public static string TryDeleteOwnedStopIntent(string path, string expectedStopId) {
        // Open exclusively (dwShareMode = 0) with GENERIC_READ | DELETE and
        // FILE_FLAG_OPEN_REPARSE_POINT so no concurrent actor can write, rename,
        // or replace this file object between ownership verification and
        // handle-bound deletion via SetFileInformationByHandle(FileDispositionInfo).
        using (SafeFileHandle handle = CreateFileW(
            path,
            GENERIC_READ | DELETE,
            0u,
            IntPtr.Zero,
            OPEN_EXISTING,
            FILE_ATTRIBUTE_NORMAL | FILE_FLAG_OPEN_REPARSE_POINT | FILE_FLAG_BACKUP_SEMANTICS,
            IntPtr.Zero)) {
            if (handle == null || handle.IsInvalid) {
                int err = Marshal.GetLastWin32Error();
                if (err == ERROR_FILE_NOT_FOUND || err == ERROR_PATH_NOT_FOUND) {
                    return "absent";
                }
                return "error:" + err.ToString();
            }

            BY_HANDLE_FILE_INFORMATION info;
            if (!GetFileInformationByHandle(handle, out info)) {
                return "error:" + Marshal.GetLastWin32Error().ToString();
            }
            if ((info.FileAttributes & FILE_ATTRIBUTE_REPARSE_POINT) != 0) {
                return "reparse";
            }
            if ((info.FileAttributes & FILE_ATTRIBUTE_DIRECTORY) != 0) {
                return "directory";
            }

            byte[] chunk = new byte[4096];
            string content;
            using (MemoryStream ms = new MemoryStream()) {
                while (true) {
                    uint readCount;
                    if (!ReadFile(handle, chunk, (uint)chunk.Length, out readCount, IntPtr.Zero)) {
                        return "error:" + Marshal.GetLastWin32Error().ToString();
                    }
                    if (readCount == 0) {
                        break;
                    }
                    if (ms.Length + readCount > MAX_STOP_BYTES) {
                        return "preserved";
                    }
                    ms.Write(chunk, 0, (int)readCount);
                }
                content = new UTF8Encoding(false).GetString(ms.ToArray());
            }

            if (content.Length > 0 && content[0] == '\uFEFF') {
                content = content.Substring(1);
            }
            string foundStopId = string.Empty;
            string[] lines = content.Split(new char[] { '\r', '\n' }, StringSplitOptions.RemoveEmptyEntries);
            for (int i = 0; i < lines.Length; i++) {
                string trimmed = lines[i].Trim();
                if (trimmed.StartsWith("stop_id=", StringComparison.Ordinal)) {
                    foundStopId = trimmed.Substring(8).Trim();
                    break;
                }
            }
            if (!string.Equals(foundStopId, expectedStopId, StringComparison.Ordinal)) {
                return "preserved";
            }

            FILE_DISPOSITION_INFO disp = new FILE_DISPOSITION_INFO();
            disp.DeleteFile = 1;
            if (!SetFileInformationByHandle(handle, FILE_DISPOSITION_INFO_CLASS, ref disp, (uint)Marshal.SizeOf(typeof(FILE_DISPOSITION_INFO)))) {
                return "error:" + Marshal.GetLastWin32Error().ToString();
            }
            return "deleted";
        }
    }
}
'@
}

function Remove-V2StopIntentStrict {
  param(
    [string]$Path,
    [string]$ExpectedStopId,
    [int]$MaxAttempts = 10
  )

  Initialize-V2NativeStopIntentHelper
  $lastStatus = ''
  for ($attempt = 0; $attempt -lt $MaxAttempts; $attempt++) {
    $status = [CpampNativeStopIntentHelper]::TryDeleteOwnedStopIntent($Path, $ExpectedStopId)
    switch ($status) {
      'deleted'   { return }
      'absent'    { return }
      'preserved' { return }
      'reparse'   { throw "Refusing to remove reparse-point stop intent ($Path)." }
      'directory' { throw "Refusing to remove directory stop intent ($Path)." }
      default     { $lastStatus = $status }
    }
    Start-Sleep -Milliseconds 100
  }
  $finalMeta = Read-V2StopIntent -Path $Path
  if (-not $finalMeta.Exists) {
    return
  }
  if ($finalMeta.Readable -and $finalMeta.StopId -ne $ExpectedStopId) {
    return
  }
  throw "Failed to remove acknowledged stop intent ($Path) ($lastStatus)."
}

function Read-V2ReadyMetadata {
  param([string]$Path)

  if (-not $Path -or -not (Test-Path -LiteralPath $Path)) {
    return [pscustomobject]@{ Exists = $false; Valid = $false; IsLegacyMarker = $false; Generation = ''; Pid = $null }
  }
  if (Test-ReparsePoint -Path $Path) {
    return [pscustomobject]@{ Exists = $false; Valid = $false; IsLegacyMarker = $false; Generation = ''; Pid = $null }
  }
  $raw = $null
  try {
    $raw = Read-Utf8TextNoBom -Path $Path
  } catch {
  }
  if ($null -eq $raw) {
    return [pscustomobject]@{ Exists = $true; Valid = $false; IsLegacyMarker = $false; Generation = ''; Pid = $null }
  }
  $trimmedAll = $raw.Trim()
  if (-not $trimmedAll) {
    return [pscustomobject]@{ Exists = $true; Valid = $false; IsLegacyMarker = $false; Generation = ''; Pid = $null }
  }
  if ($trimmedAll -eq 'ready') {
    return [pscustomobject]@{ Exists = $true; Valid = $true; IsLegacyMarker = $true; Generation = ''; Pid = $null }
  }
  $gen = ''
  $parsedPid = $null
  foreach ($line in ($raw -split "`r?`n")) {
    $trimmed = $line.Trim()
    if (-not $trimmed) { continue }
    $idx = $trimmed.IndexOf('=')
    if ($idx -lt 1) { continue }
    $k = $trimmed.Substring(0, $idx).Trim()
    $v = $trimmed.Substring($idx + 1).Trim()
    if ($k -eq 'generation') {
      $gen = $v
    } elseif ($k -eq 'pid') {
      $n = 0
      if ([int]::TryParse($v, [ref]$n) -and $n -gt 0) {
        $parsedPid = $n
      }
    }
  }
  $valid = ([bool]$gen) -or ($null -ne $parsedPid)
  return [pscustomobject]@{
    Exists         = $true
    Valid          = $valid
    IsLegacyMarker = $false
    Generation     = $gen
    Pid            = $parsedPid
  }
}

function Read-V2PidFileMetadata {
  param([string]$Path)

  if (-not $Path -or -not (Test-Path -LiteralPath $Path) -or (Test-ReparsePoint -Path $Path)) {
    return [pscustomobject]@{ Exists = $false; Valid = $false; Pid = $null; Generation = '' }
  }
  $raw = $null
  try {
    $raw = Read-Utf8TextNoBom -Path $Path
  } catch {
  }
  if (-not $raw) {
    return [pscustomobject]@{ Exists = $true; Valid = $false; Pid = $null; Generation = '' }
  }
  $trimmed = $raw.Trim()
  $parsed = 0
  if ([int]::TryParse($trimmed, [ref]$parsed) -and $parsed -gt 0) {
    return [pscustomobject]@{ Exists = $true; Valid = $true; Pid = $parsed; Generation = '' }
  }
  try {
    $obj = $trimmed | ConvertFrom-Json -ErrorAction Stop
    $gen = ''
    if ($obj.PSObject.Properties['generation'] -and $obj.generation) {
      $gen = [string]$obj.generation
    }
    if ($obj.pid -and [int]::TryParse([string]$obj.pid, [ref]$parsed) -and $parsed -gt 0) {
      return [pscustomobject]@{ Exists = $true; Valid = $true; Pid = $parsed; Generation = $gen }
    }
  } catch {
  }
  return [pscustomobject]@{ Exists = $true; Valid = $false; Pid = $null; Generation = '' }
}

function Test-V2ReadyMatchesRecord {
  param(
    [pscustomobject]$ReadyMeta,
    [int]$ExpectedPid,
    [string]$ExpectedGeneration = ''
  )

  if (-not $ReadyMeta -or -not $ReadyMeta.Exists -or -not $ReadyMeta.Valid) {
    return $false
  }
  if ($ExpectedGeneration) {
    if (-not $ReadyMeta.Generation -or $ReadyMeta.Generation -ne $ExpectedGeneration) {
      return $false
    }
    if ($ExpectedPid -gt 0 -and ($null -eq $ReadyMeta.Pid -or $ReadyMeta.Pid -ne $ExpectedPid)) {
      return $false
    }
    return $true
  }
  if ($ReadyMeta.IsLegacyMarker) {
    return $true
  }
  if ($null -ne $ReadyMeta.Pid) {
    return ($ExpectedPid -le 0) -or ($ReadyMeta.Pid -eq $ExpectedPid)
  }
  return $false
}

function Remove-V2GenerationFileIfOwned {
  param(
    [string]$Path,
    [string]$Kind,
    [string]$ExpectedGeneration = '',
    [int]$ExpectedPid = 0,
    [switch]$ExclusiveLocksHeld
  )

  # Must only run under held cross-process exclusive instance locks so no new
  # generation can replace the file between ownership inspection and deletion.
  if (-not $ExclusiveLocksHeld) {
    return
  }
  if (-not $Path -or -not (Test-Path -LiteralPath $Path) -or (Test-ReparsePoint -Path $Path)) {
    return
  }
  $item = Get-Item -LiteralPath $Path -Force -ErrorAction SilentlyContinue
  if (-not $item -or $item.PSIsContainer) {
    return
  }
  $owned = $false
  switch ($Kind) {
    'ready' {
      $meta = Read-V2ReadyMetadata -Path $Path
      if ($meta.Generation) {
        $owned = ($ExpectedGeneration -and $meta.Generation -eq $ExpectedGeneration)
      } elseif ($null -ne $meta.Pid) {
        $owned = (-not $ExpectedGeneration) -and ($ExpectedPid -gt 0 -and $meta.Pid -eq $ExpectedPid)
      } elseif ($meta.IsLegacyMarker -and (-not $ExpectedGeneration)) {
        $owned = $true
      }
    }
    'drain' {
      $meta = Read-V2ReadyMetadata -Path $Path
      if ($meta.Generation) {
        $owned = ($ExpectedGeneration -and $meta.Generation -eq $ExpectedGeneration)
      }
    }
    'pid' {
      $meta = Read-V2PidFileMetadata -Path $Path
      if ($meta.Generation) {
        $owned = ($ExpectedGeneration -and $meta.Generation -eq $ExpectedGeneration) -and ($null -eq $meta.Pid -or $ExpectedPid -le 0 -or $meta.Pid -eq $ExpectedPid)
      } elseif ($null -ne $meta.Pid) {
        $owned = ($ExpectedPid -gt 0 -and $meta.Pid -eq $ExpectedPid)
      }
    }
    'child' {
      $meta = Read-V2PidFileMetadata -Path $Path
      if ($meta.Generation) {
        $owned = ($ExpectedGeneration -and $meta.Generation -eq $ExpectedGeneration)
      } elseif ($meta.Valid -and (-not $ExpectedGeneration)) {
        $owned = $true
      }
    }
  }
  if ($owned) {
    Remove-Item -LiteralPath $Path -Force -ErrorAction SilentlyContinue
  }
}

function Remove-V2OwnedGenerationDirectory {
  param(
    [string]$TargetGeneration,
    [int]$ExpectedPid
  )

  if (-not $TargetGeneration -or -not ($TargetGeneration -match '^[A-Za-z0-9_-]{1,128}$')) {
    return
  }
  $generationsRoot = Join-Path $RunDir 'generations'
  if (-not (Test-Path -LiteralPath $generationsRoot) -or (Test-ReparsePoint -Path $generationsRoot)) {
    return
  }
  $genDir = Join-Path $generationsRoot $TargetGeneration
  if (-not (Test-Path -LiteralPath $genDir) -or (Test-ReparsePoint -Path $genDir)) {
    return
  }
  $metaPath = Join-Path $genDir 'generation.json'
  if (-not (Test-Path -LiteralPath $metaPath) -or (Test-ReparsePoint -Path $metaPath)) {
    return
  }
  try {
    $rawMeta = Read-Utf8TextNoBom -Path $metaPath
    $meta = $rawMeta | ConvertFrom-Json -ErrorAction Stop
  } catch {
    return
  }
  if ([string]$meta.generation -ne $TargetGeneration) {
    return
  }
  $metaPid = 0
  if (-not [int]::TryParse([string]$meta.pid, [ref]$metaPid) -or ($ExpectedPid -gt 0 -and $metaPid -ne $ExpectedPid)) {
    return
  }
  foreach ($known in @('generation.json', 'launcher.ready', 'launcher.drain', 'launcher.pid', 'runtime-supervisor.pid', 'manager.pid', 'ingress.pid')) {
    $knownPath = Join-Path $genDir $known
    if ((Test-Path -LiteralPath $knownPath) -and -not (Test-ReparsePoint -Path $knownPath)) {
      $f = Get-Item -LiteralPath $knownPath -Force -ErrorAction SilentlyContinue
      if ($f -and -not $f.PSIsContainer) {
        Remove-Item -LiteralPath $knownPath -Force -ErrorAction SilentlyContinue
      }
    }
  }
  # Remove generation directory non-recursively only if now empty.
  $remaining = @(Get-ChildItem -LiteralPath $genDir -Force -ErrorAction SilentlyContinue)
  if ($remaining.Count -eq 0) {
    Remove-Item -LiteralPath $genDir -Force -ErrorAction SilentlyContinue
  }
}

function Test-ProcessAlive {
  param([int]$ProcessId)

  if ($ProcessId -le 0) {
    return $false
  }
  try {
    $null = Get-Process -Id $ProcessId -ErrorAction Stop
    return $true
  } catch {
    return $false
  }
}

function Start-V2App {
  param([string[]]$AppArgs)

  if (-not (Test-Path -LiteralPath $V2LauncherBin)) {
    throw "v2 launcher binary does not exist: $V2LauncherBin"
  }

  $readyFile = Join-Path $RunDir 'launcher.ready'
  $stopFile = Join-Path $RunDir 'launcher.stop'

  $state = Get-PidRecordState
  switch ($state.State) {
    'active' {
      $activeReady = Read-V2ReadyMetadata -Path $readyFile
      $activeGen = if ($state.Record.PSObject.Properties['Generation']) { [string]$state.Record.Generation } else { '' }
      if (Test-V2ReadyMatchesRecord -ReadyMeta $activeReady -ExpectedPid $state.Record.Pid -ExpectedGeneration $activeGen) {
        Write-Host "$AppName (v2) is already running with PID $($state.Record.Pid)"
        return
      }
      if (Test-AnyV2CtlStartLockHeld) {
        throw "Refusing to start: another $AppName (v2) start is already in progress."
      }
      # Serialize against any concurrent Start-V2App completing readiness right now,
      # then re-check PID + readiness before deciding. Never terminate an active
      # launcher based on a stale not-ready observation.
      $recheckCtlLock = Try-AcquireV2CtlStartLocks
      if ($null -eq $recheckCtlLock) {
        throw "Refusing to start: another $AppName (v2) start is already in progress."
      }
      try {
        $recheckState = Get-PidRecordState
        if ($recheckState.State -eq 'active') {
          $recheckReady = Read-V2ReadyMetadata -Path $readyFile
          $recheckGen = if ($recheckState.Record.PSObject.Properties['Generation']) { [string]$recheckState.Record.Generation } else { '' }
          if (Test-V2ReadyMatchesRecord -ReadyMeta $recheckReady -ExpectedPid $recheckState.Record.Pid -ExpectedGeneration $recheckGen) {
            Write-Host "$AppName (v2) is already running with PID $($recheckState.Record.Pid)"
            return
          }
          throw "Refusing to start: $AppName (v2) (PID $($recheckState.Record.Pid)) is already running but not yet ready. Wait for readiness or run 'stop' first."
        }
      } finally {
        Release-V2Locks -Locks $recheckCtlLock.Locks
      }
    }
    'stale' {
      Assert-NoActiveV2InstanceLocks
    }
    'invalid' {
      Assert-NoActiveV2InstanceLocks
    }
    'conflict' {
      throw "Refusing to start: $PidFile points to a running process that could not be strongly verified."
    }
  }

  $ctlLocks = @(Acquire-V2CtlStartLocks)
  try {
    $prepLock = Try-AcquireV2InstanceLocks
    if ($null -eq $prepLock) {
      throw "Refusing to start: another $AppName (v2) instance currently holds an active instance lock."
    }
    try {
      if (Test-Path -LiteralPath $stopFile) {
        throw "Refusing to start: instance stop intent ($stopFile) is active."
      }
      Prepare-RuntimePaths -DeferExistingAcl
      if (Test-Path -LiteralPath $PidFile) {
        Assert-SafeRuntimeFileTarget -Path $PidFile
        Remove-Item -LiteralPath $PidFile -Force -ErrorAction SilentlyContinue
      }
      Remove-Item -LiteralPath $readyFile -Force -ErrorAction SilentlyContinue
    } finally {
      Release-V2Locks -Locks $prepLock.Locks
    }
    $env:CPAMP_NATIVE_DATA_DIR = Normalize-V2DirectoryPath -Path $DataDir
    $env:CPAMP_NATIVE_RUN_DIR = Normalize-V2DirectoryPath -Path $RunDir
    $env:CPAMP_NATIVE_LOG_DIR = Normalize-V2DirectoryPath -Path $LogDir
    $env:CPAMP_NATIVE_PID_FILE = Resolve-NormalizedPath $PidFile
    $env:CPAMP_NATIVE_LOG_FILE = Resolve-NormalizedPath $LogFile
    $env:CPAMP_ERR_LOG_FILE = Resolve-NormalizedPath $ErrLogFile
    $launcherArgs = @('--mode=native', "--home=$HomeDir")
    if ($AppArgs -and $AppArgs.Count -gt 0) {
      $launcherArgs += $AppArgs
    }

    $processId = Start-DetachedProcess -AppArgs $launcherArgs -ExecutablePath $V2LauncherBin -WorkingDir $HomeDir -DeferExistingDirAcl
    $timeoutSec = 30
    if ($env:CPAMP_STARTUP_TIMEOUT_SEC) {
      $parsedTimeout = 0
      if ([int]::TryParse($env:CPAMP_STARTUP_TIMEOUT_SEC, [ref]$parsedTimeout) -and $parsedTimeout -gt 0) {
        $timeoutSec = $parsedTimeout
      }
    }

    $deadline = (Get-Date).AddSeconds($timeoutSec)
    $initialSnapshot = Get-ProcessSnapshot -ProcessId $processId
    $ready = $false
    $readyGeneration = ''
    $observedPidGen = ''
    while ((Get-Date) -lt $deadline) {
      if (-not (Test-ProcessAlive -ProcessId $processId)) {
        break
      }
      $livePidMeta = Read-V2PidFileMetadata -Path $PidFile
      if ($livePidMeta.Valid -and $livePidMeta.Pid -eq $processId -and $livePidMeta.Generation) {
        $observedPidGen = $livePidMeta.Generation
      }
      $readyMeta = Read-V2ReadyMetadata -Path $readyFile
      if (Test-V2ReadyMatchesRecord -ReadyMeta $readyMeta -ExpectedPid $processId -ExpectedGeneration $observedPidGen) {
        $ready = $true
        $readyGeneration = if ($readyMeta.Generation) { $readyMeta.Generation } else { $observedPidGen }
        break
      }
      Start-Sleep -Milliseconds 200
    }

    $pidRecordReady = $false
    if ($ready) {
      $existingState = Get-PidRecordState
      if ($readyGeneration) {
        if ($existingState.State -eq 'active' -and $existingState.Record.Pid -eq $processId -and $existingState.Record.Generation -eq $readyGeneration) {
          $pidRecordReady = $true
        } elseif ($existingState.State -eq 'missing') {
          if ((Write-PidRecord -ProcessId $processId -Generation $readyGeneration) -and (Get-PidRecordState).State -eq 'active') {
            $pidRecordReady = $true
          }
        }
      } else {
        # Legacy launcher fallback (no generation metadata): only permitted when no
        # generation-aware PID record contradicts the legacy handoff.
        $existingPidMeta = Read-V2PidFileMetadata -Path $PidFile
        if (-not $existingPidMeta.Generation) {
          if ($existingState.State -eq 'active' -and $existingState.Record.Pid -eq $processId) {
            $pidRecordReady = $true
          } elseif (($existingState.State -eq 'missing' -or $existingState.State -eq 'stale') -and (Write-PidRecord -ProcessId $processId) -and (Get-PidRecordState).State -eq 'active') {
            $pidRecordReady = $true
          }
        }
      }
    }
    if ($ready -and $pidRecordReady) {
      Write-Host "$AppName (v2) started with PID $processId"
      Write-Host "Home: $HomeDir"
      Write-Host "Log: $LogFile"
      Write-Host "Error log: $ErrLogFile"
      return
    }

    if ($initialSnapshot -and (Test-ProcessSnapshotMatches -Expected $initialSnapshot)) {
      Stop-Process -Id $processId -Force -ErrorAction SilentlyContinue
      try {
        $initialSnapshot.Process.WaitForExit(3000) | Out-Null
      } catch {
      }
    }
    $failLock = Try-AcquireV2InstanceLocks
    if ($null -ne $failLock) {
      try {
        $failedGen = $readyGeneration
        if (-not $failedGen) {
          $failedPidMeta = Read-V2PidFileMetadata -Path $PidFile
          if ($failedPidMeta.Valid -and $failedPidMeta.Pid -eq $processId -and $failedPidMeta.Generation) {
            $failedGen = $failedPidMeta.Generation
          }
        }
        $drainFile = Join-Path $RunDir 'launcher.drain'
        Remove-V2GenerationFileIfOwned -Path $readyFile -Kind 'ready' -ExpectedGeneration $failedGen -ExpectedPid $processId -ExclusiveLocksHeld
        Remove-V2GenerationFileIfOwned -Path $drainFile -Kind 'drain' -ExpectedGeneration $failedGen -ExpectedPid $processId -ExclusiveLocksHeld
        Remove-V2GenerationFileIfOwned -Path $PidFile -Kind 'pid' -ExpectedGeneration $failedGen -ExpectedPid $processId -ExclusiveLocksHeld
        foreach ($cf in @((Join-Path $RunDir 'runtime-supervisor.pid'), (Join-Path $RunDir 'manager.pid'), (Join-Path $RunDir 'ingress.pid'))) {
          Remove-V2GenerationFileIfOwned -Path $cf -Kind 'child' -ExpectedGeneration $failedGen -ExpectedPid $processId -ExclusiveLocksHeld
        }
        Remove-V2OwnedGenerationDirectory -TargetGeneration $failedGen -ExpectedPid $processId
      } finally {
        Release-V2Locks -Locks $failLock.Locks
      }
    }
    Write-Error "$AppName (v2) failed to become ready within ${timeoutSec}s. Check logs: $LogFile and $ErrLogFile"
  } finally {
    Release-V2Locks -Locks $ctlLocks
  }
}

function Stop-V2App {
  $readyFile = Join-Path $RunDir 'launcher.ready'
  $stopFile = Join-Path $RunDir 'launcher.stop'
  $drainFile = Join-Path $RunDir 'launcher.drain'
  $childPidFiles = @(
    (Join-Path $RunDir 'runtime-supervisor.pid')
    (Join-Path $RunDir 'manager.pid')
    (Join-Path $RunDir 'ingress.pid')
  )

  $state = Get-PidRecordState
  switch ($state.State) {
    'missing' {
      $staleLock = Try-AcquireV2InstanceLocks -IncludeCtlLocks
      if ($null -ne $staleLock) {
        try {
          Remove-V2GenerationFileIfOwned -Path $readyFile -Kind 'ready' -ExclusiveLocksHeld
        } finally {
          Release-V2Locks -Locks $staleLock.Locks
        }
      }
      Write-Host "$AppName (v2) is not running"
      return
    }
    'stale' {
      $staleGen = if ($state.Record -and $state.Record.PSObject.Properties['Generation']) { [string]$state.Record.Generation } else { '' }
      $stalePid = if ($state.Record -and $state.Record.PSObject.Properties['Pid']) { [int]$state.Record.Pid } else { 0 }
      $staleLock = Try-AcquireV2InstanceLocks -IncludeCtlLocks
      if ($null -ne $staleLock) {
        try {
          Remove-V2GenerationFileIfOwned -Path $readyFile -Kind 'ready' -ExpectedGeneration $staleGen -ExpectedPid $stalePid -ExclusiveLocksHeld
          Remove-V2GenerationFileIfOwned -Path $drainFile -Kind 'drain' -ExpectedGeneration $staleGen -ExpectedPid $stalePid -ExclusiveLocksHeld
          Remove-V2GenerationFileIfOwned -Path $PidFile -Kind 'pid' -ExpectedGeneration $staleGen -ExpectedPid $stalePid -ExclusiveLocksHeld
          foreach ($cf in $childPidFiles) {
            Remove-V2GenerationFileIfOwned -Path $cf -Kind 'child' -ExpectedGeneration $staleGen -ExpectedPid $stalePid -ExclusiveLocksHeld
          }
          Remove-V2OwnedGenerationDirectory -TargetGeneration $staleGen -ExpectedPid $stalePid
        } finally {
          Release-V2Locks -Locks $staleLock.Locks
        }
      }
      Write-Host "Removed stale PID file for $AppName"
      return
    }
    'invalid' {
      $staleLock = Try-AcquireV2InstanceLocks -IncludeCtlLocks
      if ($null -ne $staleLock) {
        try {
          if ((Get-PidRecordState).State -eq 'invalid') {
            if ((Test-Path -LiteralPath $PidFile) -and -not (Test-ReparsePoint -Path $PidFile)) {
              Remove-Item -LiteralPath $PidFile -Force -ErrorAction SilentlyContinue
            }
            Remove-V2GenerationFileIfOwned -Path $readyFile -Kind 'ready' -ExclusiveLocksHeld
          }
        } finally {
          Release-V2Locks -Locks $staleLock.Locks
        }
      }
      Write-Host "Removed stale PID file for $AppName"
      return
    }
    'conflict' {
      throw "Refusing to stop: $PidFile points to a running process that could not be strongly verified."
    }
  }

  $targetGeneration = if ($state.Record.PSObject.Properties['Generation']) { [string]$state.Record.Generation } else { '' }
  $launcherPid = $state.Snapshot.Pid
  $stopId = [guid]::NewGuid().ToString('N')
  $createdStopIntent = Try-CreateV2StopIntent -Path $stopFile -StopId $stopId
  if (-not $createdStopIntent) {
    $stopId = ''
  }
  $stopped = $false
  $identityUnknown = $false
  $deadline = (Get-Date).AddSeconds(40)
  while ((Get-Date) -lt $deadline) {
    $idStatus = Get-ProcessIdentityStatus -Expected $state.Snapshot
    if ($idStatus -eq 'absent' -or $idStatus -eq 'mismatch') {
      $stopped = $true
      break
    }
    if ($idStatus -eq 'unknown') {
      $identityUnknown = $true
    } else {
      $identityUnknown = $false
    }
    Start-Sleep -Milliseconds 250
  }

  if (-not $stopped) {
    $idStatus = Get-ProcessIdentityStatus -Expected $state.Snapshot
    if ($idStatus -eq 'absent' -or $idStatus -eq 'mismatch') {
      $stopped = $true
    } elseif ($idStatus -eq 'unknown') {
      throw "Failed to stop $AppName (v2) (PID $launcherPid): unable to verify process identity; refusing to force-kill and retaining PID tracking."
    } else {
      Stop-Process -Id $launcherPid -Force -ErrorAction SilentlyContinue
      $killDeadline = (Get-Date).AddSeconds(5)
      while ((Get-Date) -lt $killDeadline) {
        $afterKillStatus = Get-ProcessIdentityStatus -Expected $state.Snapshot
        if ($afterKillStatus -eq 'absent' -or $afterKillStatus -eq 'mismatch') {
          $stopped = $true
          break
        }
        Start-Sleep -Milliseconds 100
      }
    }
  }

  if (-not $stopped) {
    if ($identityUnknown) {
      throw "Failed to stop $AppName (v2) (PID $launcherPid): process identity could not be verified."
    }
    throw "Failed to stop $AppName (v2) (PID $launcherPid): process is still running."
  }
  $cleanupLock = Wait-AcquireV2InstanceLocks -IncludeCtlLocks -TimeoutSec 10
  if ($null -ne $cleanupLock) {
    try {
      Remove-V2GenerationFileIfOwned -Path $readyFile -Kind 'ready' -ExpectedGeneration $targetGeneration -ExpectedPid $launcherPid -ExclusiveLocksHeld
      Remove-V2GenerationFileIfOwned -Path $drainFile -Kind 'drain' -ExpectedGeneration $targetGeneration -ExpectedPid $launcherPid -ExclusiveLocksHeld
      Remove-V2GenerationFileIfOwned -Path $PidFile -Kind 'pid' -ExpectedGeneration $targetGeneration -ExpectedPid $launcherPid -ExclusiveLocksHeld
      foreach ($cf in $childPidFiles) {
        Remove-V2GenerationFileIfOwned -Path $cf -Kind 'child' -ExpectedGeneration $targetGeneration -ExpectedPid $launcherPid -ExclusiveLocksHeld
      }
      Remove-V2OwnedGenerationDirectory -TargetGeneration $targetGeneration -ExpectedPid $launcherPid
      if ($createdStopIntent -and $stopId) {
        Remove-V2StopIntentStrict -Path $stopFile -ExpectedStopId $stopId
      }
    } finally {
      Release-V2Locks -Locks $cleanupLock.Locks
    }
  } elseif ($createdStopIntent -and $stopId) {
    $remainingStop = Read-V2StopIntent -Path $stopFile
    if ($remainingStop.Exists -and ((-not $remainingStop.Readable) -or ($remainingStop.StopId -eq $stopId))) {
      throw "Stopped $AppName (v2) (PID $launcherPid), but could not acquire exclusive instance locks to complete stop-intent cleanup ($stopFile)."
    }
  }
  Write-Host "$AppName (v2) stopped"
}

function Show-V2Status {
  $readyFile = Join-Path $RunDir 'launcher.ready'
  $state = Get-PidRecordState
  if ($state.State -ne 'active') {
    Show-Status
    return
  }

  $activeGen = if ($state.Record.PSObject.Properties['Generation']) { [string]$state.Record.Generation } else { '' }
  $readyMeta = Read-V2ReadyMetadata -Path $readyFile
  $readyStatus = if (Test-V2ReadyMatchesRecord -ReadyMeta $readyMeta -ExpectedPid $state.Record.Pid -ExpectedGeneration $activeGen) { 'ready' } else { 'starting' }
  Write-Host "$AppName (v2) is running with PID $($state.Record.Pid) ($readyStatus)"
  Write-Host "PID file: $PidFile"
  Write-Host "Log: $LogFile"

  foreach ($comp in @('runtime-supervisor', 'manager', 'ingress')) {
    $compPidFile = Join-Path $RunDir "$comp.pid"
    $compMeta = Read-V2PidFileMetadata -Path $compPidFile
    $genMatches = if ($activeGen) { $compMeta.Generation -eq $activeGen } else { $compMeta.Valid }
    if ($genMatches -and $compMeta.Pid -and (Test-ProcessAlive -ProcessId $compMeta.Pid)) {
      Write-Host "  ${comp}: running (PID $($compMeta.Pid))"
    } else {
      Write-Host "  ${comp}: stopped"
    }
  }
}

function Test-PathsOverlap {
  param(
    [string]$PathA,
    [string]$PathB
  )

  $normA = (Resolve-NormalizedPath $PathA).TrimEnd('\', '/')
  $normB = (Resolve-NormalizedPath $PathB).TrimEnd('\', '/')
  if ($normA -ieq $normB) {
    return $true
  }
  $prefixA = "$normA\"
  $prefixB = "$normB\"
  return $normA.StartsWith($prefixB, [System.StringComparison]::OrdinalIgnoreCase) -or
    $normB.StartsWith($prefixA, [System.StringComparison]::OrdinalIgnoreCase)
}

function Get-ProcessIdentityStatus {
  param(
    [pscustomobject]$Expected
  )

  if (-not $Expected -or -not $Expected.Pid) {
    return 'unknown'
  }

  if (-not (Test-ProcessAlive -ProcessId $Expected.Pid)) {
    return 'absent'
  }

  if (-not $Expected.StartTimeUtc -or -not $Expected.BinaryPath) {
    return 'unknown'
  }

  $current = Get-ProcessSnapshot -ProcessId $Expected.Pid
  if (-not $current -or -not $current.StartTimeUtc -or -not $current.BinaryPath) {
    return 'unknown'
  }

  if ($current.StartTimeUtc -ne $Expected.StartTimeUtc) {
    return 'mismatch'
  }

  if ((Resolve-NormalizedPath $current.BinaryPath) -ieq (Resolve-NormalizedPath $Expected.BinaryPath)) {
    return 'match'
  }

  return 'mismatch'
}

function Test-ProcessSnapshotMatches {
  param(
    [pscustomobject]$Expected
  )

  return (Get-ProcessIdentityStatus -Expected $Expected) -eq 'match'
}

function Test-ProcessBelongsToDir {
  param(
    [pscustomobject]$Snapshot,
    [string]$ExpectedDir
  )

  if (-not $Snapshot -or -not $ExpectedDir -or -not $Snapshot.BinaryPath) {
    return $false
  }

  $normDir = (Resolve-NormalizedPath $ExpectedDir).TrimEnd('\', '/')
  $dirPrefix = "$normDir\"
  $normBin = Resolve-NormalizedPath $Snapshot.BinaryPath
  return $normBin.StartsWith($dirPrefix, [System.StringComparison]::OrdinalIgnoreCase)
}

function Format-PowerShellSingleQuoted {
  param([string]$Value)
  return "'" + ($Value -replace "'", "''") + "'"
}

function Invoke-CaptureNativeCommand {
  param(
    [string]$Executable,
    [string[]]$Arguments
  )

  $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
  $psi = New-Object System.Diagnostics.ProcessStartInfo
  $psi.FileName = $Executable
  $psi.UseShellExecute = $false
  $psi.RedirectStandardOutput = $true
  $psi.RedirectStandardError = $true
  $psi.StandardOutputEncoding = $utf8NoBom
  $psi.StandardErrorEncoding = $utf8NoBom
  $psi.CreateNoWindow = $true
  if ($psi.PSObject.Properties['ArgumentList']) {
    foreach ($arg in $Arguments) {
      [void]$psi.ArgumentList.Add($arg)
    }
  } else {
    $escaped = foreach ($arg in $Arguments) {
      if ($arg -match '[\s"]') {
        '"' + ($arg -replace '(\\*)"', '$1$1\"' -replace '(\\+)$', '$1$1') + '"'
      } else {
        $arg
      }
    }
    $psi.Arguments = $escaped -join ' '
  }
  $proc = [System.Diagnostics.Process]::Start($psi)
  try {
    $stdoutTask = $proc.StandardOutput.ReadToEndAsync()
    $stderrTask = $proc.StandardError.ReadToEndAsync()
    $proc.WaitForExit()
    return [pscustomobject]@{
      ExitCode = $proc.ExitCode
      StdOut   = $stdoutTask.GetAwaiter().GetResult()
      StdErr   = $stderrTask.GetAwaiter().GetResult()
    }
  } finally {
    $proc.Dispose()
  }
}

function Write-MigrateEvidence {
  param(
    [string]$StateDir,
    [string]$BundleDir,
    [string]$Status,
    [string]$FromDir,
    [string]$LegacyDataDir,
    [string]$TargetDataDir,
    [string]$ErrorMessage = ''
  )

  Assert-NoReparsePointAncestors -Path $StateDir
  Ensure-PrivateDirectory -Path $StateDir -ManageExisting:$true
  $evidencePath = Join-Path $StateDir 'migrate-from-v1-state.json'
  if (Test-Path -LiteralPath $evidencePath) {
    if (Test-ReparsePoint -Path $evidencePath) {
      throw "Refusing reparse-point migration state file: $evidencePath"
    }
    $existing = Get-Item -LiteralPath $evidencePath -Force
    if ($existing.PSIsContainer) {
      throw "Refusing directory at migration state file path: $evidencePath"
    }
  }
  $payload = [ordered]@{
    status        = $Status
    fromDir       = $FromDir
    legacyDataDir = $LegacyDataDir
    targetDataDir = $TargetDataDir
    bundleDir     = $BundleDir
    stateDir      = $StateDir
    updatedAtUtc  = (Get-Date).ToUniversalTime().ToString('o')
  }
  if ($ErrorMessage) {
    $payload.error = $ErrorMessage
  }
  $jsonText = ($payload | ConvertTo-Json -Depth 4) + "`n"
  $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
  $tmpPath = Join-Path $StateDir ('.migrate-from-v1-state.tmp.' + [System.IO.Path]::GetRandomFileName())
  $fs = $null
  try {
    $fs = [System.IO.File]::Open($tmpPath, [System.IO.FileMode]::CreateNew, [System.IO.FileAccess]::Write, [System.IO.FileShare]::None)
    $bytes = $utf8NoBom.GetBytes($jsonText)
    $fs.Write($bytes, 0, $bytes.Length)
    $fs.Flush()
    $fs.Dispose()
    $fs = $null
    Set-PrivateAcl -Path $tmpPath
    if (Test-Path -LiteralPath $evidencePath) {
      [System.IO.File]::Replace($tmpPath, $evidencePath, [System.Management.Automation.Language.NullString]::Value, $false)
    } else {
      [System.IO.File]::Move($tmpPath, $evidencePath)
    }
    Set-PrivateAcl -Path $evidencePath
  } catch {
    if ($null -ne $fs) { $fs.Dispose() }
    if (Test-Path -LiteralPath $tmpPath) { Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue }
    throw
  }
}

function Invoke-MigrateFromV1 {
  param([string[]]$Options = @())

  $fromDir = $null
  $fromCpaDir = $null
  $externalCpaUrl = $null
  $scratchDir = $null
  $hasFromCpaVersion = $false
  $hasFromCpaService = $false
  $hasHttpAddr = $false
  $dryRun = $false
  $confirm = $false

  for ($i = 0; $i -lt $Options.Count; $i++) {
    switch ($Options[$i]) {
      '--from-dir' {
        if ($i + 1 -ge $Options.Count) { throw 'Missing value for --from-dir' }
        $fromDir = $Options[++$i]
      }
      '--from-cpa-dir' {
        if ($i + 1 -ge $Options.Count) { throw 'Missing value for --from-cpa-dir' }
        $fromCpaDir = $Options[++$i]
      }
      '--from-cpa-version' {
        if ($i + 1 -ge $Options.Count) { throw 'Missing value for --from-cpa-version' }
        $null = $Options[++$i]
        $hasFromCpaVersion = $true
      }
      '--cpa-version' {
        if ($i + 1 -ge $Options.Count) { throw 'Missing value for --cpa-version' }
        $null = $Options[++$i]
        $hasFromCpaVersion = $true
      }
      '--from-cpa-service' {
        if ($i + 1 -ge $Options.Count) { throw 'Missing value for --from-cpa-service' }
        $null = $Options[++$i]
        $hasFromCpaService = $true
      }
      '--http-addr' {
        if ($i + 1 -ge $Options.Count) { throw 'Missing value for --http-addr' }
        $null = $Options[++$i]
        $hasHttpAddr = $true
      }
      '--external-cpa-url' {
        if ($i + 1 -ge $Options.Count) { throw 'Missing value for --external-cpa-url' }
        $externalCpaUrl = $Options[++$i]
      }
      '--scratch-dir' {
        if ($i + 1 -ge $Options.Count) { throw 'Missing value for --scratch-dir' }
        $scratchDir = $Options[++$i]
      }
      '--dry-run' {
        $dryRun = $true
      }
      '--confirm' {
        $confirm = $true
      }
      default {
        throw "Unknown migrate-from-v1 option: $($Options[$i])"
      }
    }
  }

  if ($fromCpaDir) {
    throw '--from-cpa-dir is not supported by Windows migrate-from-v1: Windows migrate-from-v1 currently migrates 1.x Manager data only.'
  }
  if ($hasFromCpaVersion) {
    throw '--from-cpa-version / --cpa-version is not supported by Windows migrate-from-v1: Windows migrate-from-v1 currently migrates 1.x Manager data only.'
  }
  if ($hasFromCpaService) {
    throw '--from-cpa-service is not supported by Windows migrate-from-v1: Windows migrate-from-v1 currently migrates 1.x Manager data only.'
  }
  if ($externalCpaUrl) {
    throw '--external-cpa-url is not supported by Windows migrate-from-v1: Windows migrate-from-v1 currently migrates 1.x Manager data only.'
  }
  if ($hasHttpAddr) {
    throw '--http-addr is not supported by Windows migrate-from-v1: configure HTTP_ADDR in cpamp.env instead.'
  }
  if ($dryRun -and $confirm) {
    throw '--dry-run and --confirm cannot be combined.'
  }
  if (-not $dryRun -and -not $confirm) {
    throw 'migrate-from-v1 requires --confirm for non-dry-run execution (or pass --dry-run to preview).'
  }
  if (-not $fromDir) {
    throw 'migrate-from-v1 requires --from-dir <path>'
  }
  if (-not (Test-Path -LiteralPath $fromDir)) {
    throw "1.x source directory does not exist: $fromDir"
  }
  if (-not (Test-Path -LiteralPath $V2ManagerBin)) {
    throw "v2 manager binary does not exist: $V2ManagerBin"
  }

  $normFromDir = Resolve-NormalizedPath $fromDir
  $normHomeDir = Resolve-NormalizedPath $HomeDir
  $legacyDataDir = Join-Path $normFromDir 'data'
  if (-not (Test-Path -LiteralPath $legacyDataDir)) {
    $legacyDataDir = $normFromDir
  }
  $targetDataDir = Resolve-NormalizedPath $DataDir
  $bundleParent = Join-Path $normHomeDir 'upgrade-backups'
  $bundleDir = Join-Path $bundleParent 'upgrade-bundle'
  $stateDir = Join-Path $normHomeDir 'upgrade-state'
  $normScratchDir = if ($scratchDir) { Resolve-NormalizedPath $scratchDir } else { '' }

  foreach ($checkedPath in @($normFromDir, $legacyDataDir, $normHomeDir, $targetDataDir, $bundleParent, $bundleDir, $stateDir)) {
    Assert-NoReparsePointAncestors -Path $checkedPath
  }
  if ($normScratchDir) {
    Assert-NoReparsePointAncestors -Path $normScratchDir
  }

  $sourceRoots = @($normFromDir, $legacyDataDir)
  $targetRoots = @($normHomeDir, $targetDataDir, $bundleParent, $bundleDir, $stateDir)
  if ($normScratchDir) {
    $targetRoots += $normScratchDir
  }
  foreach ($srcRoot in $sourceRoots) {
    foreach ($dstRoot in $targetRoots) {
      if (Test-PathsOverlap -PathA $srcRoot -PathB $dstRoot) {
        throw "Refusing overlapping source ($srcRoot) and target ($dstRoot) paths."
      }
    }
  }
  if ((Test-PathsOverlap -PathA $stateDir -PathB $bundleParent) -or
      (Test-PathsOverlap -PathA $stateDir -PathB $bundleDir) -or
      (Test-PathsOverlap -PathA $stateDir -PathB $targetDataDir) -or
      (Test-PathsOverlap -PathA $bundleParent -PathB $targetDataDir) -or
      (Test-PathsOverlap -PathA $bundleDir -PathB $targetDataDir)) {
    throw "Refusing overlapping target migration paths (data=$targetDataDir, backup=$bundleDir, state=$stateDir)."
  }
  if ($normScratchDir) {
    foreach ($dstRoot in @($targetDataDir, $bundleParent, $bundleDir, $stateDir)) {
      if (Test-PathsOverlap -PathA $normScratchDir -PathB $dstRoot) {
        throw "Refusing overlapping scratch directory ($normScratchDir) and target migration path ($dstRoot)."
      }
    }
  }

  $scratchArgs = @()
  $scratchHint = ''
  if ($normScratchDir) {
    $scratchArgs += @('--scratch-dir', $normScratchDir)
    $scratchHint = ' --scratch-dir ' + (Format-PowerShellSingleQuoted $normScratchDir)
  }

  if ($dryRun) {
    $dryRes = Invoke-CaptureNativeCommand -Executable $V2ManagerBin -Arguments (@('upgrade', 'preflight', '--legacy', $legacyDataDir, '--target-dir', $targetDataDir, '--bundle', $bundleDir) + $scratchArgs)
    if ($dryRes.StdOut) { Write-Host $dryRes.StdOut.TrimEnd() }
    if ($dryRes.StdErr) { [Console]::Error.WriteLine($dryRes.StdErr.TrimEnd()) }
    if ($dryRes.ExitCode -ne 0) {
      throw "Upgrade dry-run preflight failed (exit $($dryRes.ExitCode))."
    }
    Write-Host 'Dry-run preflight completed.'
    return
  }

  $qMgr = Format-PowerShellSingleQuoted $V2ManagerBin
  $qLegacy = Format-PowerShellSingleQuoted $legacyDataDir
  $qTarget = Format-PowerShellSingleQuoted $targetDataDir
  $qBundle = Format-PowerShellSingleQuoted $bundleDir
  $qCtl = Format-PowerShellSingleQuoted (Join-Path $normHomeDir 'cpampctl.ps1')

  $manageTargetData = Should-ManageExistingDirectory -Path $targetDataDir
  if (Test-Path -LiteralPath $targetDataDir) {
    Assert-SafeRuntimeDirectory -Path $targetDataDir -ManageExisting:$manageTargetData
  }
  foreach ($managedDir in @($bundleParent, $stateDir)) {
    if (Test-Path -LiteralPath $managedDir) {
      Assert-SafeRuntimeDirectory -Path $managedDir -ManageExisting:$true
    }
  }

  Write-MigrateEvidence -StateDir $stateDir -BundleDir $bundleDir -Status 'stopping_v1' -FromDir $normFromDir -LegacyDataDir $legacyDataDir -TargetDataDir $targetDataDir
  $stoppedLegacyV1 = $false
  foreach ($legacyName in @('cpa-manager-plus', 'cpamp')) {
    $legacyPidFile = Join-Path (Join-Path $normFromDir 'run') "$legacyName.pid"
    if (-not (Test-Path -LiteralPath $legacyPidFile)) {
      continue
    }
    $legacyState = Get-PidRecordState -TargetPidFile $legacyPidFile
    switch ($legacyState.State) {
      'active' {
        if (-not (Test-ProcessBelongsToDir -Snapshot $legacyState.Snapshot -ExpectedDir $normFromDir)) {
          throw "Refusing to stop 1.x ${legacyName}: PID $($legacyState.Record.Pid) from $legacyPidFile does not belong to $normFromDir."
        }
        Write-Host "Stopping running 1.x $legacyName (PID $($legacyState.Record.Pid))..."
        Stop-Process -Id $legacyState.Record.Pid -ErrorAction SilentlyContinue
        Start-Sleep -Seconds 2
        $idStatus = Get-ProcessIdentityStatus -Expected $legacyState.Snapshot
        if ($idStatus -eq 'match') {
          Stop-Process -Id $legacyState.Record.Pid -Force -ErrorAction SilentlyContinue
          $killDeadline = (Get-Date).AddSeconds(5)
          while ((Get-Date) -lt $killDeadline) {
            $idStatus = Get-ProcessIdentityStatus -Expected $legacyState.Snapshot
            if ($idStatus -eq 'absent' -or $idStatus -eq 'mismatch') {
              break
            }
            Start-Sleep -Milliseconds 100
          }
        }
        if ($idStatus -ne 'absent' -and $idStatus -ne 'mismatch') {
          throw "Failed to confirm 1.x ${legacyName} (PID $($legacyState.Record.Pid)) stopped (status: $idStatus); refusing to proceed with migration."
        }
        $stoppedLegacyV1 = $true
      }
      'conflict' {
        throw "Refusing to stop 1.x ${legacyName}: PID file $legacyPidFile points to a running process that could not be strongly verified."
      }
      default {
        # missing, stale, or invalid PID file: nothing running to stop
      }
    }
  }

  $createdTargetDataDir = -not (Test-Path -LiteralPath $targetDataDir)
  Ensure-PrivateDirectory -Path $targetDataDir -ManageExisting:$manageTargetData
  $createdBundleParent = -not (Test-Path -LiteralPath $bundleParent)
  Ensure-PrivateDirectory -Path $bundleParent -ManageExisting:$true
  Write-MigrateEvidence -StateDir $stateDir -BundleDir $bundleDir -Status 'running' -FromDir $normFromDir -LegacyDataDir $legacyDataDir -TargetDataDir $targetDataDir
  $reconcilePending = $false
  $reconcilePendingStdOut = ''
  $reconcilePendingStdErr = ''
  try {
    $preflightArgs = @('upgrade', 'preflight', '--legacy', $legacyDataDir, '--target-dir', $targetDataDir, '--bundle', $bundleDir) + $scratchArgs + @('--json')
    $preflightRes = Invoke-CaptureNativeCommand -Executable $V2ManagerBin -Arguments $preflightArgs
    $preflightObj = $null
    try { $preflightObj = $preflightRes.StdOut | ConvertFrom-Json } catch {}
    $preflightReady = ($null -ne $preflightObj -and ($preflightObj.ready -is [bool]) -and $preflightObj.ready)
    if ($preflightRes.ExitCode -ne 0 -or -not $preflightReady) {
      if ($preflightRes.StdOut) { [Console]::Error.WriteLine($preflightRes.StdOut.TrimEnd()) }
      if ($preflightRes.StdErr) { [Console]::Error.WriteLine($preflightRes.StdErr.TrimEnd()) }
      if ($createdTargetDataDir -and (Test-Path -LiteralPath $targetDataDir) -and (@(Get-ChildItem -LiteralPath $targetDataDir -Force).Count -eq 0)) {
        Remove-Item -LiteralPath $targetDataDir -Force -ErrorAction SilentlyContinue
      }
      if ($createdBundleParent -and (Test-Path -LiteralPath $bundleParent) -and (@(Get-ChildItem -LiteralPath $bundleParent -Force).Count -eq 0)) {
        Remove-Item -LiteralPath $bundleParent -Force -ErrorAction SilentlyContinue
      }
      throw "Upgrade preflight failed or blocked migration (exit $($preflightRes.ExitCode))."
    }

    $runArgs = @('upgrade', 'run', '--legacy', $legacyDataDir, '--target', $targetDataDir, '--bundle', $bundleDir) + $scratchArgs
    $runRes = Invoke-CaptureNativeCommand -Executable $V2ManagerBin -Arguments $runArgs
    if ($runRes.StdOut) { Write-Host $runRes.StdOut.TrimEnd() }
    if ($runRes.StdErr) { [Console]::Error.WriteLine($runRes.StdErr.TrimEnd()) }
    if ($runRes.ExitCode -ne 0) {
      throw "Upgrade run failed (exit $($runRes.ExitCode))."
    }

    $reconcileArgs = @('upgrade', 'reconcile', '--legacy', $legacyDataDir, '--target', $targetDataDir, '--bundle', $bundleDir, '--json') + $scratchArgs
    $reconcileRes = Invoke-CaptureNativeCommand -Executable $V2ManagerBin -Arguments $reconcileArgs
    $reconcileObj = $null
    try { $reconcileObj = $reconcileRes.StdOut | ConvertFrom-Json } catch {}
    $reconcileErrCode = if ($null -ne $reconcileObj -and $reconcileObj.PSObject.Properties['errorCode'] -and ($reconcileObj.errorCode -is [string])) { $reconcileObj.errorCode } else { '' }
    $reconcilePreflightReady = ($null -ne $reconcileObj -and $null -ne $reconcileObj.preflight -and ($reconcileObj.preflight.ready -is [bool]) -and $reconcileObj.preflight.ready)
    $reconcileRecordedTrue = ($null -ne $reconcileObj -and $null -ne $reconcileObj.report -and ($reconcileObj.report.recorded -is [bool]) -and $reconcileObj.report.recorded)
    $reconcileRecordedFalse = ($null -ne $reconcileObj -and $null -ne $reconcileObj.report -and ($reconcileObj.report.recorded -is [bool]) -and (-not $reconcileObj.report.recorded))
    if ($reconcileRes.ExitCode -eq 0) {
      if (-not $reconcilePreflightReady -or -not $reconcileRecordedTrue -or $reconcileErrCode) {
        if ($reconcileRes.StdOut) { [Console]::Error.WriteLine($reconcileRes.StdOut.TrimEnd()) }
        if ($reconcileRes.StdErr) { [Console]::Error.WriteLine($reconcileRes.StdErr.TrimEnd()) }
        throw 'Reconcile returned exit 0 without a recorded ready report.'
      }
      Write-MigrateEvidence -StateDir $stateDir -BundleDir $bundleDir -Status 'reconciled' -FromDir $normFromDir -LegacyDataDir $legacyDataDir -TargetDataDir $targetDataDir
    } elseif ($reconcileRes.ExitCode -eq 1 -and $reconcileErrCode -eq 'upgrade_reconcile_mismatch' -and $reconcilePreflightReady -and $reconcileRecordedFalse) {
      Write-MigrateEvidence -StateDir $stateDir -BundleDir $bundleDir -Status 'reconcile-pending' -FromDir $normFromDir -LegacyDataDir $legacyDataDir -TargetDataDir $targetDataDir -ErrorMessage 'upgrade_reconcile_mismatch'
      $reconcilePending = $true
      $reconcilePendingStdOut = $reconcileRes.StdOut
      $reconcilePendingStdErr = $reconcileRes.StdErr
    } else {
      if ($reconcileRes.StdOut) { [Console]::Error.WriteLine($reconcileRes.StdOut.TrimEnd()) }
      if ($reconcileRes.StdErr) { [Console]::Error.WriteLine($reconcileRes.StdErr.TrimEnd()) }
      throw "Reconcile refused ($(if ($reconcileErrCode) { $reconcileErrCode } else { "exit $($reconcileRes.ExitCode)" }))."
    }
  } catch {
    if ($stoppedLegacyV1) {
      [Console]::Error.WriteLine("Note: the 1.x Manager process was stopped; 1.x data at $legacyDataDir was left untouched.")
    }
    Write-MigrateEvidence -StateDir $stateDir -BundleDir $bundleDir -Status 'failed' -FromDir $normFromDir -LegacyDataDir $legacyDataDir -TargetDataDir $targetDataDir -ErrorMessage $_.Exception.Message
    throw
  }
  if ($reconcilePending) {
    if ($reconcilePendingStdOut) { [Console]::Error.WriteLine($reconcilePendingStdOut.TrimEnd()) }
    if ($reconcilePendingStdErr) { [Console]::Error.WriteLine($reconcilePendingStdErr.TrimEnd()) }
    [Console]::Error.WriteLine('Reconciliation requires an explicit operator decision (upgrade_reconcile_mismatch); no discrepancies were silently accepted.')
    [Console]::Error.WriteLine('Review the mismatch report above, then acknowledge each affected UTC day (replace YYYY-MM-DD and repeat --acknowledge per affected day) before connecting CPA and running verify:')
    [Console]::Error.WriteLine("  & $qMgr upgrade reconcile --legacy $qLegacy --target $qTarget --bundle $qBundle$scratchHint --acknowledge 'YYYY-MM-DD'")
    exit 1
  }
  $qTargetDb = Format-PowerShellSingleQuoted (Join-Path $targetDataDir 'usage.sqlite')
  Write-Host 'Manager data copy-in and reconciliation from 1.x to v2 completed.'
  Write-Host "Backup bundle: $bundleDir"
  Write-Host "Migration state: $(Join-Path $stateDir 'migrate-from-v1-state.json')"
  Write-Host 'Next steps to finish v2 activation (External CPA; legacy Managed CPA import is Linux-only):'
  Write-Host '  1. Connect your External CPA v8 instance (replace the URL and management key file path with your values):'
  Write-Host "     & $qMgr upgrade external-connect --cpa-base-url 'http://127.0.0.1:8317' --management-key-file 'C:\path\to\cpa-management.key' --legacy $qLegacy --target $qTarget --bundle $qBundle$scratchHint"
  Write-Host '  2. Verify and commit the v2 management route:'
  Write-Host "     & $qMgr upgrade verify --legacy $qLegacy --target $qTarget --bundle $qBundle$scratchHint --control-base-path /console"
  Write-Host '  3. Start v2 and inspect routes:'
  if (-not $DataDirIsDefault) {
    Write-Host "     `$env:USAGE_DATA_DIR = $qTarget; & $qCtl start"
  } else {
    Write-Host "     & $qCtl start"
  }
  Write-Host "     & $qMgr access show --db-path $qTargetDb"
}

function Start-App {
  param([string[]]$AppArgs)

  if (-not (Test-Path -LiteralPath $Binary)) {
    throw "Binary does not exist: $Binary"
  }

  $state = Get-PidRecordState
  switch ($state.State) {
    'active' {
      Write-Host "$AppName is already running with PID $($state.Record.Pid)"
      return
    }
    'stale' {
      Remove-Item -LiteralPath $PidFile -Force -ErrorAction SilentlyContinue
    }
    'invalid' {
      Remove-Item -LiteralPath $PidFile -Force -ErrorAction SilentlyContinue
    }
    'conflict' {
      throw "Refusing to start: $PidFile points to a running process that could not be strongly verified."
    }
  }

  Prepare-RuntimePaths
  Prepare-PrivateFile -Path $PidFile
  Clear-Content -LiteralPath $PidFile -ErrorAction SilentlyContinue
  Remove-Item -LiteralPath $PidFile -Force -ErrorAction SilentlyContinue

  $processId = Start-DetachedProcess -AppArgs $AppArgs
  Start-Sleep -Seconds 1

  if ((Write-PidRecord -ProcessId $processId) -and (Get-PidRecordState).State -eq 'active') {
    Write-Host "$AppName started with PID $processId"
    Write-Host "Log: $LogFile"
    Write-Host "Error log: $ErrLogFile"
    return
  }

  Stop-Process -Id $processId -ErrorAction SilentlyContinue
  Remove-Item -LiteralPath $PidFile -Force -ErrorAction SilentlyContinue
  Write-Error "$AppName failed to start. Check logs: $LogFile and $ErrLogFile"
}

function Stop-App {
  $state = Get-PidRecordState
  switch ($state.State) {
    'missing' {
      Write-Host "$AppName is not running"
      return
    }
    'stale' {
      Remove-Item -LiteralPath $PidFile -Force -ErrorAction SilentlyContinue
      Write-Host "Removed stale PID file for $AppName"
      return
    }
    'invalid' {
      Remove-Item -LiteralPath $PidFile -Force -ErrorAction SilentlyContinue
      Write-Host "Removed stale PID file for $AppName"
      return
    }
    'conflict' {
      throw "Refusing to stop: $PidFile points to a running process that could not be strongly verified."
    }
  }

  Stop-Process -Id $state.Snapshot.Pid
  for ($i = 0; $i -lt 10; $i++) {
    Start-Sleep -Seconds 1
    if ((Get-PidRecordState).State -ne 'active') {
      Remove-Item -LiteralPath $PidFile -Force -ErrorAction SilentlyContinue
      Write-Host "$AppName stopped"
      return
    }
  }

  throw "$AppName did not stop within 10 seconds. PID: $($state.Snapshot.Pid)"
}

function Show-Status {
  $state = Get-PidRecordState
  switch ($state.State) {
    'active' {
      Write-Host "$AppName is running with PID $($state.Record.Pid)"
      Write-Host "PID file: $PidFile"
      Write-Host "Log: $LogFile"
      return
    }
    'missing' {
      Write-Host "$AppName is not running"
      exit 1
    }
    'stale' {
      Write-Host "$AppName is not running; stale PID file: $PidFile"
      exit 1
    }
    'invalid' {
      Write-Host "$AppName is not running; stale PID file: $PidFile"
      exit 1
    }
    'conflict' {
      Write-Host "$AppName status is unknown; $PidFile points to a running process that could not be strongly verified."
      exit 1
    }
  }
}

function Show-Logs {
  param([string[]]$Options = @())

  if ($Options.Count -gt 1) {
    throw "Usage: .\cpampctl.ps1 logs [lines|-f|--follow]"
  }

  $option = if ($Options.Count -eq 1) { $Options[0] } else { $null }
  $lineCount = 80
  $follow = $false

  if ($option -eq '-f' -or $option -eq '--follow') {
    $follow = $true
  } elseif ($option) {
    $parsedLineCount = 0
    if (-not [int]::TryParse($option, [ref]$parsedLineCount) -or $parsedLineCount -lt 1) {
      throw "Invalid log line count: $option"
    }
    $lineCount = $parsedLineCount
  }

  if (-not (Test-Path -LiteralPath $LogFile) -and -not (Test-Path -LiteralPath $ErrLogFile)) {
    throw "Log files do not exist yet: $LogFile and $ErrLogFile"
  }

  if ($follow) {
    Get-Content -LiteralPath $LogFile, $ErrLogFile -Tail 80 -Wait -ErrorAction SilentlyContinue
    return
  }

  Get-Content -LiteralPath $LogFile, $ErrLogFile -Tail $lineCount -ErrorAction SilentlyContinue
}

$Command = if ($args.Count -gt 0) { $args[0] } else { 'status' }
$AppArgs = if ($args.Count -gt 1) { $args[1..($args.Count - 1)] } else { @() }

switch ($Command) {
  'start' {
    if (Test-V2Mode) { Start-V2App -AppArgs $AppArgs } else { Start-App -AppArgs $AppArgs }
  }
  'stop' {
    if (Test-V2Mode) { Stop-V2App } else { Stop-App }
  }
  'restart' {
    if (Test-V2Mode) {
      Stop-V2App
      Start-V2App -AppArgs $AppArgs
    } else {
      Stop-App
      Start-App -AppArgs $AppArgs
    }
  }
  'status' {
    if (Test-V2Mode) { Show-V2Status } else { Show-Status }
  }
  'logs' { Show-Logs -Options $AppArgs }
  'migrate-from-v1' { Invoke-MigrateFromV1 -Options $AppArgs }
  { $_ -in @('help', '-h', '--help') } { Show-Usage }
  default {
    Show-Usage
    exit 1
  }
}
