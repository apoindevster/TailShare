$ErrorActionPreference = 'Stop'
$scheduler = New-Object -ComObject 'Schedule.Service'
$scheduler.Connect()
$folder = $scheduler.GetFolder('\')
$sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$name = "TailShare-$sid"
$marker = 'TailShare managed user task'
$action = $env:TAILSHARE_ACTION
$task = $null
try { $task = $folder.GetTask($name) } catch {
    if ($_.Exception.GetBaseException().HResult -ne -2147024894) { throw }
}
if ($task -and $task.Definition.RegistrationInfo.Description -ne $marker) {
    throw 'Refusing to modify an unmanaged task.'
}
if ($action -eq 'status') {
    $enabled = $false
    if ($task) { $enabled = $task.Definition.Triggers.Item(1).Enabled }
    @{Installed=[bool]$task; Running=($task.State -eq 4); Enabled=$enabled} | ConvertTo-Json -Compress
    return
}
if ($action -eq 'install') {
    $def = $scheduler.NewTask(0)
    $def.RegistrationInfo.Description = $marker
    $def.Principal.UserId = $sid
    $def.Principal.LogonType = 3 # interactive token, no stored credentials
    $def.Principal.RunLevel = 0
    $def.Settings.ExecutionTimeLimit = 'PT0S'
    $def.Settings.DisallowStartIfOnBatteries = $false
    $def.Settings.StopIfGoingOnBatteries = $false
    $def.Settings.MultipleInstances = 2 # ignore a second start
    $trigger = $def.Triggers.Create(9) # logon of this user only
    $trigger.UserId = $sid
    $trigger.Enabled = $false
    if ($task) { $trigger.Enabled = $task.Definition.Triggers.Item(1).Enabled }
    $exec = $def.Actions.Create(0)
    $exec.Path = $env:TAILSHARE_EXE
    $exec.Arguments = 'daemon --background'
    $null = $folder.RegisterTaskDefinition($name, $def, 6, $sid, $null, 3)
    'Installed user task. Run tailshare service enable --now to start it at login.'
    return
}
if (!$task) { throw 'Run tailshare service install first.' }
if ($action -in 'enable','disable') {
    $def = $task.Definition
    $def.Triggers.Item(1).Enabled = ($action -eq 'enable')
    $task = $folder.RegisterTaskDefinition($name, $def, 4, $sid, $null, 3)
    if ($env:TAILSHARE_NOW -ne 'true') { 'Login policy updated.'; return }
    if ($action -eq 'enable') { $action = 'start' } else { $action = 'stop' }
}
if ($action -in 'stop','restart','uninstall') {
    $task.Stop(0)
    for ($i = 0; $i -lt 100 -and $task.State -eq 4; $i++) { Start-Sleep -Milliseconds 100 }
    if ($task.State -eq 4) { throw 'Task is still stopping.' }
}
if ($action -eq 'uninstall') { $folder.DeleteTask($name, 0) }
if ($action -in 'start','restart') { $null = $task.Run($null) }
'Service updated.'
