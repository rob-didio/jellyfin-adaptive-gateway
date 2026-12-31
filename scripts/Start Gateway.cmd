@echo off
setlocal
cd /d "%~dp0" || exit /b 1
if exist gateway.json goto run
.\gateway.exe -setup
if errorlevel 1 goto failed
:run
.\gateway.exe -config gateway.json
if errorlevel 1 goto failed
exit /b 0
:failed
echo Check the message above and INSTALL.md. To reconfigure, run .\gateway.exe -setup.
pause
exit /b 1
