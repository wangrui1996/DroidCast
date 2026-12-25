@echo off
setlocal EnableExtensions DisableDelayedExpansion
cd /d "%~dp0"
if not exist .env (
    copy .env.example .env >nul
    echo Edit .env and set ADMIN_TOKEN, then run again.
    pause
    exit /b 1
)
for /f "usebackq eol=# tokens=1,* delims==" %%A in (".env") do (
    if /i "%%A"=="ADMIN_TOKEN" set "ADMIN_TOKEN=%%B"
    if /i "%%A"=="LISTEN_ADDR" set "LISTEN_ADDR=%%B"
    if /i "%%A"=="TZ" set "TZ=%%B"
)
if not defined ADMIN_TOKEN goto invalid
if "%ADMIN_TOKEN%"=="CHANGE_ME" goto invalid
if not defined LISTEN_ADDR set "LISTEN_ADDR=0.0.0.0:8080"
set "DATABASE_PATH=%~dp0data\droidcast.db"
set "ADB_PATH=%~dp0adb\adb.exe"
set /p SCRCPY_VERSION=<"%~dp0scrcpy\version.txt"
set "SCRCPY_SERVER_PATH=%~dp0scrcpy\scrcpy-server-v%SCRCPY_VERSION%"
if not exist data mkdir data
if not exist "%SCRCPY_SERVER_PATH%" goto failed
"%ADB_PATH%" version >nul
if errorlevel 1 goto failed
"%~dp0droidcast.exe"
set "RESULT=%ERRORLEVEL%"
pause
exit /b %RESULT%
:invalid
echo Set ADMIN_TOKEN in .env using a random hexadecimal string.
pause
exit /b 1
:failed
echo Runtime dependency check failed.
pause
exit /b 1
