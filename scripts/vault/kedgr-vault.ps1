#Requires -Version 7.4
# kedgr-vault: copy Kedgr key files to a Bitwarden vault.
# Layout: docs/user-guide.md "Copy the key to a Bitwarden vault".

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version 3.0

$usage = 'usage: kedgr-vault keys [--project PROJECT] [-e ENV] [--folder NAME | --no-folder]'

function Exit-Usage([string]$Message) {
    [Console]::Error.WriteLine("kedgr-vault: $Message")
    [Console]::Error.WriteLine($usage)
    exit 2
}

function Invoke-Keys([string[]]$Rest) {
    $project = ''
    $environment = ''
    $folder = ''
    $noFolder = $false
    for ($i = 0; $i -lt $Rest.Count; $i++) {
        $flag = $Rest[$i]
        if ($flag -cin '-h', '--help', 'help') {
            [Console]::Out.WriteLine($usage)
            exit 0
        }
        if ($flag -cin '--project', '-e', '--folder') {
            $i++
            if ($i -ge $Rest.Count -or $Rest[$i] -cin '', '--project', '-e', '--folder', '--no-folder', '-h', '--help', '--') {
                Exit-Usage "$flag needs a value"
            }
        }
        switch -CaseSensitive ($flag) {
            '--project' {
                if ($project -ne '') { Exit-Usage '--project was given twice' }
                $project = $Rest[$i]
                if ($project -cnotmatch '^[a-z0-9][a-z0-9_-]{0,62}\z') { Exit-Usage 'invalid project' }
            }
            '-e' {
                if ($environment -ne '') { Exit-Usage '-e was given twice' }
                $environment = $Rest[$i]
                if ($environment -cnotmatch '^[a-z0-9][a-z0-9-]{0,62}\z') { Exit-Usage 'invalid environment' }
            }
            '--folder' {
                if ($folder -ne '') { Exit-Usage '--folder was given twice' }
                if ($noFolder) { Exit-Usage '--folder and --no-folder cannot be combined' }
                $folder = $Rest[$i]
            }
            '--no-folder' {
                if ($noFolder) { Exit-Usage '--no-folder was given twice' }
                if ($folder -ne '') { Exit-Usage '--folder and --no-folder cannot be combined' }
                $noFolder = $true
            }
            default { Exit-Usage 'unknown argument for keys' }
        }
    }
    [Console]::Error.WriteLine('kedgr-vault: keys is not implemented yet')
    exit 1
}

# The script can run in the caller's PowerShell process. Restore its settings
# even when help or a usage error exits early.
$saved = @{}
$oldOut = [Console]::OutputEncoding
try {
    foreach ($name in 'BW_CLEANEXIT', 'BW_RESPONSE', 'BW_RAW', 'BW_PRETTY', 'BW_QUIET') {
        $saved[$name] = [Environment]::GetEnvironmentVariable($name)
        [Environment]::SetEnvironmentVariable($name, $null)
    }
    [Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)

    if ($args.Count -eq 0 -or $args[0] -ceq '') { Exit-Usage 'expected a command' }
    if ($args[0] -cin '-h', '--help', 'help') {
        [Console]::Out.WriteLine($usage)
        exit 0
    }
    if ($args[0] -ceq 'keys') { Invoke-Keys @($args | Select-Object -Skip 1) }
    Exit-Usage 'unknown command'
}
finally {
    foreach ($name in $saved.Keys) {
        [Environment]::SetEnvironmentVariable($name, $saved[$name])
    }
    [Console]::OutputEncoding = $oldOut
}
