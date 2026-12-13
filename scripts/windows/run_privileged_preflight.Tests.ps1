#Requires -Version 5.1

. (Join-Path $PSScriptRoot 'windows_bundle_check.ps1')

Describe 'privileged preflight AutoTune result contract' {

    It 'accepts only the expected no-winner outcome while Happ provides connectivity' {
        $stdout = Join-Path $TestDrive 'no-winner.stdout.log'
        [IO.File]::WriteAllText($stdout, 'AUTOTUNE_RESULT_JSON={"cancelled":false,"completed":false,"error":"no profile improved connectivity without regressions","error_category":"AUTOTUNE_INTERNAL_FAILURE","lifecycle_failures":0,"profiles_attempted":0,"profiles_completed":0,"profiles_failed_to_start":0,"profiles_total":13}', [Text.Encoding]::UTF8)
        $capture = [pscustomobject]@{ timedOut=$false; exitCode=1; stdout=$stdout }

        (Test-AutoTuneTerminalResult $capture -AllowNoWinner) | Should Be $null
        (Test-AutoTuneTerminalResult $capture) | Should Be 'PROCESS_EXIT_1'
    }

    It 'requires a healthy baseline and no activation for a no-action result' {
        $stdout = Join-Path $TestDrive 'no-action.stdout.log'
        $capture = [pscustomobject]@{ timedOut=$false; exitCode=0; stdout=$stdout }
        $json = 'AUTOTUNE_RESULT_JSON={"completed":true,"cancelled":false,"lifecycle_failures":0,"profiles_total":2,"profiles_attempted":0,"profiles_completed":0,"profiles_failed_to_start":0,"winner":"","no_action_needed":true,"baseline_available":1,"baseline":{"A":{"OK":true}}}'
        [IO.File]::WriteAllText($stdout, $json)
        (Test-AutoTuneTerminalResult $capture) | Should Be $null
        [IO.File]::WriteAllText($stdout, $json.Replace('"OK":true','"OK":false'))
        (Test-AutoTuneTerminalResult $capture) | Should Be 'AUTOTUNE_RESULT_INCOHERENT'
    }

    It 'rejects no-winner outcomes with lifecycle failures' {
        $stdout = Join-Path $TestDrive 'lifecycle.stdout.log'
        [IO.File]::WriteAllText($stdout, 'AUTOTUNE_RESULT_JSON={"cancelled":false,"completed":false,"error":"no profile improved connectivity without regressions","error_category":"AUTOTUNE_INTERNAL_FAILURE","lifecycle_failures":1,"profiles_attempted":0,"profiles_completed":0,"profiles_failed_to_start":0,"profiles_total":13}', [Text.Encoding]::UTF8)

        (Test-AutoTuneTerminalResult ([pscustomobject]@{ timedOut=$false; exitCode=1; stdout=$stdout }) -AllowNoWinner) | Should Be 'PROCESS_EXIT_1'
    }
}
