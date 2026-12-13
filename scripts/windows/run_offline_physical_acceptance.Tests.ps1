#Requires -Version 5.1

$workerPath = Join-Path $PSScriptRoot 'run_offline_physical_acceptance.ps1'
. (Join-Path $PSScriptRoot 'windows_bundle_check.ps1')

function Import-HarnessFunctions([string[]]$Names) {
    $tokens = $null
    $errors = $null
    $ast = [Management.Automation.Language.Parser]::ParseFile($workerPath, [ref]$tokens, [ref]$errors)
    if ($errors.Count -ne 0) { throw $errors[0].Message }

    $definitions = $ast.FindAll({
        param($node)
        $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -in $Names
    }, $true) | ForEach-Object { $_.Extent.Text }
    Invoke-Expression (($definitions -join [Environment]::NewLine) -replace '(?m)^function ', 'function global:')
}

Describe 'offline physical acceptance harness helpers' {
    BeforeAll {
        Import-HarnessFunctions @('Save-Results', 'Get-ProcessTreeIds', 'Stop-HarnessProcessTree', 'Register-HarnessProcess', 'Invoke-Captured', 'Invoke-BoundedDiagnostic', 'Get-RecommendedStageResult', 'Get-CapturedStageResult')
    }

    BeforeEach {
        $script:trackedProcesses = @()
    }

    It 'persists the latest complete JSON result without leaving a temporary file' {
        $resultPath = Join-Path $TestDrive 'result.json'
        $results = [ordered]@{ status = 'RUNNING'; sequence = 1 }

        Save-Results
        $results.status = 'COMPLETE'
        $results.sequence = 2
        Save-Results

        $saved = Get-Content $resultPath -Raw | ConvertFrom-Json
        $saved.status | Should Be 'COMPLETE'
        $saved.sequence | Should Be 2
        Test-Path "$resultPath.tmp" | Should Be $false
    }

    It 'keeps diagnostic output as JSON text without serializing filesystem metadata' {
        $bundle = $TestDrive
        $probe = Invoke-BoundedDiagnostic 'sample' '[pscustomobject]@{ reachable = $true }'
        $probe.status | Should Be 'PASS'
        # Use a shallow depth so a regression cannot expand the full PSDrive graph.
        $saved = $probe | ConvertTo-Json -Depth 3 | ConvertFrom-Json
        ($saved.payload -is [string]) | Should Be $true
        ($saved.payload | ConvertFrom-Json).reachable | Should Be $true
    }

    It 'stops only the tracked process tree' {
        $process = Start-Process cmd.exe -ArgumentList '/d','/c','powershell.exe -NoProfile -Command Start-Sleep 30' -PassThru
        try {
            Start-Sleep -Milliseconds 300
            @(Get-ProcessTreeIds $process.Id).Count | Should BeGreaterThan 0

            Stop-HarnessProcessTree $process
            $process.WaitForExit(5000) | Out-Null
            $process.HasExited | Should Be $true
        } finally {
            if (-not $process.HasExited) { Stop-Process -Id $process.Id -Force -ErrorAction SilentlyContinue }
        }
    }

    It 'fails closed on malformed, missing, duplicate, and contradictory AutoTune terminal results' {
        $valid = '{"completed":true,"cancelled":false,"lifecycle_failures":0,"profiles_total":2,"profiles_attempted":2,"profiles_completed":2,"profiles_failed_to_start":0,"winner":"Recommended","winner_score":1,"baseline":{}}'
        $cases = @(
            @{ name='valid'; text="AUTOTUNE_RESULT_JSON=$valid`n"; expected='PASS' },
            @{ name='already-open'; text='AUTOTUNE_RESULT_JSON={"completed":true,"cancelled":false,"lifecycle_failures":0,"profiles_total":2,"profiles_attempted":0,"profiles_completed":0,"profiles_failed_to_start":0,"winner":"","winner_score":0,"no_action_needed":true,"baseline_available":1,"baseline":{"A":{"OK":true}}}'; expected='PASS' },
            @{ name='false-open'; text='AUTOTUNE_RESULT_JSON={"completed":true,"cancelled":false,"lifecycle_failures":0,"profiles_total":2,"profiles_attempted":0,"profiles_completed":0,"profiles_failed_to_start":0,"winner":"","winner_score":0,"no_action_needed":true,"baseline_available":1,"baseline":{"A":{"OK":false}}}'; expected='FAIL' },
            @{ name='missing'; text='ordinary output'; expected='FAIL' },
            @{ name='malformed'; text='AUTOTUNE_RESULT_JSON={'; expected='FAIL' },
            @{ name='duplicate'; text="AUTOTUNE_RESULT_JSON=$valid`nAUTOTUNE_RESULT_JSON=$valid`n"; expected='FAIL' },
            @{ name='lifecycle'; text='AUTOTUNE_RESULT_JSON={"completed":true,"cancelled":false,"lifecycle_failures":1,"profiles_total":1,"profiles_attempted":1,"profiles_completed":1,"profiles_failed_to_start":0,"winner":"Recommended","winner_score":1,"baseline":{}}'; expected='FAIL' },
            @{ name='incomplete'; text='AUTOTUNE_RESULT_JSON={"completed":false,"cancelled":false,"lifecycle_failures":0,"profiles_total":1,"profiles_attempted":1,"profiles_completed":1,"profiles_failed_to_start":0,"winner":"Recommended","winner_score":1,"baseline":{}}'; expected='FAIL' }
        )
        foreach ($case in $cases) {
            $stdout = Join-Path $TestDrive "$($case.name).stdout.log"
            [IO.File]::WriteAllText($stdout, $case.text, [Text.Encoding]::UTF8)
            $result = Test-AutoTuneTerminalResult ([pscustomobject]@{ timedOut=$false; exitCode=0; stdout=$stdout })
            if ($case.expected -eq 'PASS') { $result | Should Be $null } else { $result | Should Not Be $null }
        }
    }

    It 'requires all four probes and the same owned engine across the measurement' {
        $run = [pscustomobject]@{ timedOut=$false; exitCode=0; probes=@(); ownedAcrossProbes=$true; activeState=@{processes=@(@{ProcessName='winws2'})} }
        (Get-RecommendedStageResult $run).status | Should Be 'FAIL'
        $run.probes = @(1..4 | ForEach-Object { @{ok=$true} })
        (Get-RecommendedStageResult $run).status | Should Be 'PASS'
        $run.ownedAcrossProbes = $false
        (Get-RecommendedStageResult $run).status | Should Be 'FAIL'
    }

    It 'captures a completed process exit code without a stale process state' {
        $bundle = $TestDrive

        $capture = Invoke-Captured 'exit-zero' $env:ComSpec @('/d','/c','exit 0') 5

        $capture.timedOut | Should Be $false
        $capture.exitCode | Should Be 0
    }

    It 'does not coerce a failed child or absent exit code to success' {
        $bundle = $TestDrive
        $capture = Invoke-Captured 'exit-failure' $env:ComSpec @('/d','/c','exit 17') 5
        $capture.exitCode | Should Be 17
        (Get-CapturedStageResult 'KERNEL' $capture).status | Should Be 'FAIL'
        (Get-CapturedStageResult 'KERNEL' ([pscustomobject]@{ timedOut=$false; exitCode=$null })).status | Should Be 'FAIL'
        (Get-CapturedStageResult 'KERNEL' ([pscustomobject]@{ timedOut=$true; exitCode=$null })).error | Should Be 'PROCESS_TIMEOUT'
    }

    It 'distinguishes a complete TLS report with outages from missing or duplicate evidence' {
        $path = Join-Path $TestDrive 'tls.txt'
        $lines = @('x YouTube FAIL (timeout)','x Discord FAIL (timeout)','x Instagram FAIL (timeout)','+ Cloudflare OK (75 ms)','+ Ozon OK (35 ms)')
        $lines | Set-Content -LiteralPath $path
        $stage = Get-TlsProbeStage 0 $false $path
        $stage.status | Should Be 'PASS'
        ($stage.reachable -join ',') | Should Be 'Cloudflare,Ozon'
        ($stage.failed -join ',') | Should Be 'YouTube,Discord,Instagram'
        (Get-TlsProbeStage 17 $false $path).status | Should Be 'FAIL'
        (Get-TlsProbeStage $null $false $path).status | Should Be 'FAIL'
        (Get-TlsProbeStage $null $true $path).error | Should Be 'PROCESS_TIMEOUT'
        $lines[0..3] | Set-Content -LiteralPath $path
        (Get-TlsProbeStage 0 $false $path).error | Should Be 'INCOMPLETE_TLS_REPORT'
        $lines[0] | Add-Content -LiteralPath $path
        (Get-TlsProbeStage 0 $false $path).error | Should Be 'DUPLICATE_TLS_TARGET'
    }

    It 'fails closed unless every required acceptance stage passes exactly once' {
        Import-HarnessFunctions @('Get-AcceptanceVerdict')
        $required = @('CLEAN_WINDOW','KERNEL','RECOMMENDED_FIELD','TLS_PROBE_OUTPUT','CONCURRENT_START','AUTOTUNE','LAUNCHERS','CLEANUP')
        $passing = @($required | ForEach-Object { [pscustomobject]@{ name=$_; status='PASS' } })
        (Get-AcceptanceVerdict $passing) | Should Be 'PASS'
        (Get-AcceptanceVerdict @($passing + [pscustomobject]@{ name='TLS_PROBE_OUTPUT'; status='FAIL' })) | Should Be 'FAIL'
        (Get-AcceptanceVerdict @($passing | Where-Object name -ne 'CLEANUP')) | Should Be 'FAIL'
        (Get-AcceptanceVerdict @($passing + [pscustomobject]@{ name='AUTOTUNE'; status='PASS' })) | Should Be 'FAIL'
        $tlsFailure = @($passing | ForEach-Object { [pscustomobject]@{ name=$_.name; status=$_.status } })
        ($tlsFailure | Where-Object name -eq 'TLS_PROBE_OUTPUT').status = 'FAIL'
        (Get-AcceptanceVerdict $tlsFailure) | Should Be 'FAIL'
    }
}
