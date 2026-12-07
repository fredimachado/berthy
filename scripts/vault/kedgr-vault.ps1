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
    # Batch shims pass arguments through cmd.exe.
    if (([IO.Path]::GetExtension($bw) -in '.cmd', '.bat') -and ($Arguments -match '[%&|<>^!"]')) {
        throw [VaultFailure]::new("bw could not $Step (bw.cmd cannot pass an argument safely: use the standalone bw.exe)")
    }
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

function ConvertFrom-BwToken([Newtonsoft.Json.Linq.JToken]$Token) {
    if ($Token -is [Newtonsoft.Json.Linq.JObject]) {
        $object = [Management.Automation.OrderedHashtable]::new()
        foreach ($property in $Token.Properties()) {
            $object[$property.Name] = ConvertFrom-BwToken $property.Value
        }
        return $object
    }
    if ($Token -is [Newtonsoft.Json.Linq.JArray]) {
        $items = [Collections.Generic.List[object]]::new()
        foreach ($entry in $Token.Children()) {
            $items.Add((ConvertFrom-BwToken $entry))
        }
        return ,($items.ToArray())
    }
    return ([Newtonsoft.Json.Linq.JValue]$Token).Value
}

function Assert-BwId([string]$Step, [object]$Id) {
    if ($Id -isnot [string] -or $Id -cnotmatch '^[0-9A-Za-z][0-9A-Za-z-]*\z') {
        throw [VaultFailure]::new("bw could not $Step (unexpected output)")
    }
}

function ConvertFrom-BwJson([string]$Step, [string]$Text, [string]$Shape) {
    $message = "bw could not $Step (unexpected output)"
    try {
        # Keep string values verbatim, including date-like folder names on PowerShell 7.4.
        $reader = [Newtonsoft.Json.JsonTextReader]::new([IO.StringReader]::new($Text))
        try {
            $reader.DateParseHandling = [Newtonsoft.Json.DateParseHandling]::None
            $token = [Newtonsoft.Json.Linq.JToken]::ReadFrom($reader)
            if ($reader.Read()) { throw [VaultFailure]::new($message) }
            $data = ConvertFrom-BwToken $token
        } finally {
            $reader.Close()
        }
    } catch {
        throw [VaultFailure]::new($message)
    }
    if ($Shape -cin 'items', 'folders' -and $data -is [array]) {
        foreach ($item in $data) {
            if ($item -isnot [hashtable] -or $item['name'] -isnot [string]) {
                throw [VaultFailure]::new($message)
            }
            $hasNullFolderId = $Shape -ceq 'folders' -and $item.ContainsKey('id') -and $null -eq $item['id']
            if ($item['id'] -isnot [string] -and -not $hasNullFolderId) {
                throw [VaultFailure]::new($message)
            }
        }
        return ,$data
    }
    if ($data -is [hashtable]) {
        if ($Shape -ceq 'status' -and $data['status'] -is [string]) { return $data }
        if ($Shape -ceq 'id' -or ($Shape -ceq 'attachment' -and $data['attachments'] -is [array])) {
            Assert-BwId $Step $data['id']
            return $data
        }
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

function Invoke-BwCreate([string]$Step, [string]$Object, [string]$Json) {
    $encoded = Invoke-Bw 'encode the request' @('encode') $Json
    if ([string]::IsNullOrEmpty($encoded)) {
        throw [VaultFailure]::new('bw could not encode the request (unexpected output)')
    }
    $text = Invoke-Bw $Step @('create', $Object) $encoded
    ConvertFrom-BwJson $Step $text 'id'
}

function Find-Items([string]$Note, [switch]$Archived) {
    $arguments = @('list', 'items', '--search', $Note)
    if ($Archived) { $arguments += '--archived' }
    $text = Invoke-Bw 'list items' $arguments
    $items = ConvertFrom-BwJson 'list items' $text 'items'
    $items | Where-Object { [string]::Equals($_['name'], $Note, [StringComparison]::Ordinal) }
}

function Test-PersonalNote([hashtable]$Item) {
    $type = $Item['type']
    return ($type -is [long] -or $type -is [double]) -and $type -eq 2 -and $null -eq $Item['organizationId']
}

function Resolve-Folder {
    if (-not $folderState.Resolved) {
        $folderState.Resolved = $true
        try {
            if (-not $noFolder) {
                $text = Invoke-Bw 'list folders' @('list', 'folders')
                $folders = ConvertFrom-BwJson 'list folders' $text 'folders'
                $matches = @($folders | Where-Object {
                    -not [string]::IsNullOrEmpty($_['id']) -and [string]::Equals($_['name'], $folder, [StringComparison]::Ordinal)
                })
                switch ($matches.Count) {
                    0 {
                        $json = ConvertTo-Json -InputObject @{name = $folder} -Compress
                        $created = Invoke-BwCreate 'create the folder' 'folder' $json
                        $folderState.Id = $created['id']
                    }
                    1 {
                        Assert-BwId 'list folders' $matches[0]['id']
                        $folderState.Id = $matches[0]['id']
                    }
                    default { throw [VaultFailure]::new("the vault has $($matches.Count) folders named `"$folder`"") }
                }
            }
        } catch [VaultFailure] {
            $folderState.Error = $_.Exception.Message
        }
    }
    if ($null -ne $folderState.Error) { throw [VaultFailure]::new($folderState.Error) }
    return $folderState.Id
}

function New-Note([string]$Note, [string]$Text, [object[]]$Fields) {
    $payload = [ordered]@{
        organizationId = $null
        folderId = (Resolve-Folder)
        type = 2
        name = $Note
        notes = $Text
        favorite = $false
        fields = $Fields
        login = $null
        secureNote = @{type = 0}
        card = $null
        identity = $null
        reprompt = 1
    }
    $json = ConvertTo-Json -InputObject $payload -Depth 10 -Compress
    Invoke-BwCreate 'create the note' 'item' $json
}

function Resolve-EnvNote([string]$Project, [string]$Env) {
    $note = "kedgr $Project/$Env key"
    $items = @(Find-Items $note)
    switch ($items.Count) {
        0 {
            if (@(Find-Items $note -Archived).Count -ne 0) {
                throw [VaultFailure]::new("the vault item `"$note`" is archived: unarchive it, then run this again")
            }
            $text = "Encryption key copies for the Kedgr environment $Project/$Env. Each attachment is one key; the part of its name before .key is the key ID. Keep every attachment: backups and state snapshots need the key they were made with. To rebuild a server, download the attachment and pass it to kedgr setup with --key-file."
            $item = New-Note $note $text @()
            return @{Item = $item; Step = 'create the note'; Error = $null}
        }
        1 {
            if (-not (Test-PersonalNote $items[0])) {
                throw [VaultFailure]::new("the vault item `"$note`" is not a personal Secure Note")
            }
            Assert-BwId 'list items' $items[0]['id']
            return @{Item = $items[0]; Step = 'list items'; Error = $null}
        }
        default { throw [VaultFailure]::new("the vault has $($items.Count) items named `"$note`"") }
    }
}

function Find-Attachments([hashtable]$Item, [string]$Name) {
    $attachments = $Item['attachments']
    if ($null -eq $attachments) { return }
    if ($attachments -isnot [array]) {
        throw [VaultFailure]::new('bw could not attach the file (unexpected output)')
    }
    foreach ($attachment in $attachments) {
        if ($attachment -isnot [hashtable] -or $attachment['id'] -isnot [string] -or $attachment['fileName'] -isnot [string]) {
            throw [VaultFailure]::new('bw could not attach the file (unexpected output)')
        }
        if ([string]::Equals($attachment['fileName'], $Name, [StringComparison]::Ordinal)) { $attachment }
    }
}

function Confirm-Attachment([IO.FileInfo]$File, [string]$ItemId, [string]$AttachmentId) {
    $download = Join-Path $work.FullName $File.Name
    try {
        $null = Invoke-Bw "download the vault's copy" @('get', 'attachment', $AttachmentId, '--itemid', $ItemId, '--output', $download)
        if (-not [IO.File]::Exists($download)) {
            throw [VaultFailure]::new("bw could not download the vault's copy (unexpected output)")
        }
        try {
            $same = (Get-FileHash -LiteralPath $File.FullName -Algorithm SHA256).Hash -ceq
                (Get-FileHash -LiteralPath $download -Algorithm SHA256).Hash
        } catch {
            throw [VaultFailure]::new("could not compare the vault's copy with this file")
        }
        if (-not $same) {
            throw [VaultFailure]::new("the vault's copy differs from this file: delete that attachment in the vault, then run this again")
        }
    } finally {
        Remove-Item -LiteralPath $download -Force -ErrorAction SilentlyContinue
    }
}

function Save-Key([IO.FileInfo]$File, [hashtable]$NoteState) {
    try {
        if ($null -ne $NoteState.Error) { throw [VaultFailure]::new($NoteState.Error) }
        $attachments = @(Find-Attachments $NoteState.Item $File.Name)
        $status = 'already saved'
        if ($attachments.Count -eq 0) {
            $text = Invoke-Bw 'attach the file' @('create', 'attachment', '--file', $File.FullName, '--itemid', $NoteState.Item['id'])
            $NoteState.Item = ConvertFrom-BwJson 'attach the file' $text 'attachment'
            $NoteState.Step = 'attach the file'
            $attachments = @(Find-Attachments $NoteState.Item $File.Name)
            if ($attachments.Count -eq 0) {
                throw [VaultFailure]::new('bw could not attach the file (unexpected output)')
            }
            $status = 'saved'
        }
        if ($attachments.Count -gt 1) {
            throw [VaultFailure]::new("the note has $($attachments.Count) attachments named $($File.Name)")
        }
        Assert-BwId $NoteState.Step $attachments[0]['id']
        Confirm-Attachment $File $NoteState.Item['id'] $attachments[0]['id']
        [Console]::Out.WriteLine("$($File.Name): $status")
        return $true
    } catch [VaultFailure] {
        [Console]::Out.WriteLine("$($File.Name): not saved: $($_.Exception.Message)")
        return $false
    }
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
    $keys = [Collections.Generic.Dictionary[string,IO.FileInfo]]::new([StringComparer]::Ordinal)
    foreach ($file in (Get-ChildItem -LiteralPath $keyDir -File -Force -ErrorAction SilentlyContinue)) {
        if ($file.Name -cnotmatch '^kedgr\.[a-z0-9][a-z0-9_-]{0,62}\.[a-z0-9][a-z0-9-]{0,62}\.[0-9a-f]{16}\.key\z' -or
            ($file.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
            (-not $IsWindows -and $file.UnixStat.ItemType -ne 'File')) {
            continue
        }
        $parts = $file.Name.Split('.')
        if (($project -eq '' -or $project -ceq $parts[1]) -and ($environment -eq '' -or $environment -ceq $parts[2])) {
            $keys.Add($file.Name, $file)
        }
    }
    if ($keys.Count -eq 0) { Exit-Vault "no key copies to save in $keyDir" }
    [string[]]$names = @($keys.Keys)
    [Array]::Sort($names, [StringComparer]::Ordinal)
    try {
        $work = [IO.Directory]::CreateTempSubdirectory('kedgr-vault-')
    } catch {
        Exit-Vault 'could not make a private temporary folder'
    }
    try {
        Require-Unlocked
        if ($folder -eq '') { $folder = 'Kedgr' }
        $folderState = @{Resolved = $false; Id = $null; Error = $null}
        $currentScope = ''
        $exitCode = 0
        foreach ($name in $names) {
            $file = $keys[$name]
            if ($file.Length -ne 32) {
                [Console]::Out.WriteLine("${name}: not saved: not 32 bytes")
                $exitCode = 1
                continue
            }
            $parts = $name.Split('.')
            $scope = "$($parts[1])/$($parts[2])"
            if ($scope -cne $currentScope) {
                $currentScope = $scope
                try {
                    $noteState = Resolve-EnvNote $parts[1] $parts[2]
                } catch [VaultFailure] {
                    $noteState = @{Error = $_.Exception.Message}
                }
            }
            if (-not (Save-Key $file $noteState)) { $exitCode = 1 }
        }
        exit $exitCode
    } catch [VaultFailure] {
        Exit-Vault $_.Exception.Message
    } finally {
        # A scanner can hold a freshly downloaded file briefly.
        for ($attempt = 1; $attempt -le 5; $attempt++) {
            Remove-Item -LiteralPath $work.FullName -Recurse -Force -ErrorAction SilentlyContinue
            if (-not (Test-Path -LiteralPath $work.FullName)) { break }
            if ($attempt -lt 5) { Start-Sleep -Milliseconds 500 }
        }
        if (Test-Path -LiteralPath $work.FullName) {
            Exit-Vault "could not remove the private temporary folder $($work.FullName): delete it by hand"
        }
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
    $OutputEncoding = [Text.UTF8Encoding]::new($false)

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
