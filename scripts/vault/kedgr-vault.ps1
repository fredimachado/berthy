#Requires -Version 7.4
# kedgr-vault: copy Kedgr key files to a Bitwarden vault.
# Layout: docs/user-guide.md "Copy the key to a Bitwarden vault".

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version 3.0

class VaultFailure : Exception {
    VaultFailure([string]$message) : base($message) {}
}

$usage = 'usage: kedgr-vault keys [--project PROJECT] [-e ENV] [--folder NAME | --no-folder]'
$lockedMessage = 'the vault is locked: unlock it with bw, set BW_SESSION, then run this again'
$notLoggedInMessage = 'bw is not logged in: log in and unlock with bw, set BW_SESSION, then run this again'

function Exit-Usage([string]$Message) {
    [Console]::Error.WriteLine("kedgr-vault: $Message")
    [Console]::Error.WriteLine($usage)
    exit 2
}

function Exit-Vault([string]$Message) {
    [Console]::Error.WriteLine("kedgr-vault: $Message")
    exit 1
}

function Exit-Backfill {
    [Console]::Error.WriteLine('kedgr-vault: bw failed with KeyIdBackfillError: this bw calls an endpoint that Vaultwarden does not serve yet (dani-garcia/vaultwarden#7750).')
    Exit-Vault 'use bw 2026.8.0 with Vaultwarden until it does.'
}

function Invoke-Bw([string]$Step, [string[]]$Arguments, [string]$InputText) {
    # A caller can opt into terminating errors for native exit codes.
    $PSNativeCommandUseErrorActionPreference = $false
    $all = if ($PSBoundParameters.ContainsKey('InputText')) {
        $InputText | & $bw --nointeraction @Arguments 2>&1
    } else {
        & $bw --nointeraction @Arguments 2>&1
    }
    $code = $LASTEXITCODE
    if ($code -eq 0) {
        return @($all | Where-Object { $_ -isnot [Management.Automation.ErrorRecord] }) -join "`n"
    }
    $err = @($all | Where-Object { $_ -is [Management.Automation.ErrorRecord] } | ForEach-Object { "$_" }) -join "`n"
    if ($err.Contains('KeyIdBackfillError') -or $err.Contains('API call failed during user key id backfill')) { Exit-Backfill }
    if ($err.Contains('Vault is locked.')) { Exit-Vault $lockedMessage }
    if ($err.Contains('You are not logged in.')) { Exit-Vault $notLoggedInMessage }
    if ($err.Contains('Premium status is required to use this feature.')) {
        throw [VaultFailure]::new('the vault needs Premium or an organization for attachments')
    }
    throw [VaultFailure]::new("bw could not $Step (exit $code)")
}

function ConvertFrom-BwJson([string]$Step, [string]$Text, [string]$Shape) {
    $message = "bw could not $Step (unexpected output)"
    try {
        $data = ConvertFrom-Json -InputObject $Text -AsHashtable -NoEnumerate
    } catch {
        throw [VaultFailure]::new($message)
    }
    if ($Shape -ceq 'status' -and $data -is [hashtable]) {
        $status = $data['status']
        # PowerShell can parse an ISO date string as DateTime. It is still a JSON string.
        if ($status -is [string] -or $status -is [datetime]) { return $data }
    }
    throw [VaultFailure]::new($message)
}

function Require-Unlocked {
    $text = Invoke-Bw 'report its status' @('status')
    $status = ConvertFrom-BwJson 'report its status' $text 'status'
    switch -CaseSensitive ($status['status']) {
        'unlocked' {}
        'unauthenticated' { Exit-Vault $notLoggedInMessage }
        default { Exit-Vault $lockedMessage }
    }
    $null = Invoke-Bw 'sync the vault' @('sync')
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
    $bwCommand = Get-Command bw -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($null -eq $bwCommand) { Exit-Vault 'bw is not on PATH: install the Bitwarden CLI' }
    $bw = $bwCommand.Path
    $homeDir = if ($IsWindows) { $env:USERPROFILE } else { $env:HOME }
    if ([string]::IsNullOrEmpty($homeDir)) { Exit-Vault 'no home folder' }
    $keyDir = Join-Path $homeDir '.kedgr' 'keys'
    $keyCopy = Get-ChildItem -LiteralPath $keyDir -File -Force -ErrorAction SilentlyContinue |
        Where-Object {
            $_.Name -cmatch '^kedgr\.[a-z0-9][a-z0-9_-]{0,62}\.[a-z0-9][a-z0-9-]{0,62}\.[0-9a-f]{16}\.key\z' -and
            -not ($_.Attributes -band [IO.FileAttributes]::ReparsePoint) -and
            ($IsWindows -or $_.UnixStat.ItemType -eq 'File')
        } |
        Select-Object -First 1
    if ($null -eq $keyCopy) { Exit-Vault "no key copies to save in $keyDir" }
    try {
        $work = [IO.Directory]::CreateTempSubdirectory('kedgr-vault-')
    } catch {
        Exit-Vault 'could not make a private temporary folder'
    }
    try {
        Require-Unlocked
        Exit-Vault 'keys is not implemented yet'
    } catch [VaultFailure] {
        Exit-Vault $_.Exception.Message
    } finally {
        Remove-Item -LiteralPath $work.FullName -Recurse -Force -ErrorAction SilentlyContinue
    }
}

# The script can run in the caller's PowerShell process. Restore its settings
# even when help or a usage error exits early.
$saved = @{}
$oldOut = [Console]::OutputEncoding
try {
    foreach ($name in 'BW_CLEANEXIT', 'BW_RESPONSE', 'BW_RAW', 'BW_PRETTY', 'BW_QUIET') {
        $saved[$name] = [Environment]::GetEnvironmentVariable($name)
        # PowerShell can bind $null to an empty string, which newer .NET keeps.
        [Environment]::SetEnvironmentVariable($name, [NullString]::Value)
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
        if ($null -eq $saved[$name]) {
            [Environment]::SetEnvironmentVariable($name, [NullString]::Value)
        } else {
            [Environment]::SetEnvironmentVariable($name, $saved[$name])
        }
    }
    [Console]::OutputEncoding = $oldOut
}
