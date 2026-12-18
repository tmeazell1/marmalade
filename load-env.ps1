param(
    [string]$Path = (Join-Path $PSScriptRoot '.env')
)

$values = @{}
$lineNumber = 0
foreach ($line in [System.IO.File]::ReadAllLines((Resolve-Path -LiteralPath $Path).Path)) {
    $lineNumber++
    $line = $line.Trim()
    if ($line -eq '' -or $line.StartsWith('#')) {
        continue
    }

    if ($line -notmatch '^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$') {
        throw "Invalid environment assignment on line $lineNumber."
    }

    $name = $Matches[1]
    $value = $Matches[2].Trim()
    if ($value.StartsWith('"') -or $value.StartsWith("'")) {
        $quote = $value.Substring(0, 1)
        if ($value.Length -lt 2 -or -not $value.EndsWith($quote)) {
            throw "Unterminated quoted value on line $lineNumber."
        }
        $value = $value.Substring(1, $value.Length - 2)
    }
    $values[$name] = $value
}

foreach ($name in $values.Keys) {
    [System.Environment]::SetEnvironmentVariable($name, $values[$name], 'Process')
}
Write-Host "Loaded $($values.Count) variables into this PowerShell process."
