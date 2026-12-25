@echo off
setlocal
cd /d "%~dp0"

rem Compatibility launcher for shortcuts made for older releases.
rem The desktop EXE is the primary entry point; no console window is opened here.
if exist "%~dp0pengpai-desktop.exe" (
  start "" "%~dp0pengpai-desktop.exe" %*
  exit /b 0
)

echo pengpai-desktop.exe was not found next to this script.
pause
exit /b 2
