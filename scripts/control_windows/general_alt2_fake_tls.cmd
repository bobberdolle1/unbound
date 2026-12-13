@echo off
chcp 65001 >nul
title UNBOUND — Alternative 2 (Fake TLS) Strategy

setlocal
set "duration="
if "%~1"=="--acceptance-smoke" set "duration=--run-duration=6s"
net session >nul 2>&1
if %errorLevel% neq 0 (
    if defined duration exit /b 1
    powershell -Command "Start-Process '%~dpnx0' -Verb RunAs"
    exit /b
)

cd /d "%~dp0"
if exist "%~dp0Unbound.exe" (
    "%~dp0Unbound.exe" --cli --profile alt2 %duration%
) else if exist "%~dp0..\Unbound.exe" (
    "%~dp0..\Unbound.exe" --cli --profile alt2 %duration%
) else if exist "%~dp0..\..\build\bin\Unbound.exe" (
    "%~dp0..\..\build\bin\Unbound.exe" --cli --profile alt2 %duration%
) else (
    echo [!] Ошибка: Unbound.exe не найден!
    exit /b 1
)
exit /b %errorlevel%
