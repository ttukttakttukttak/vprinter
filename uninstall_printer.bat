@echo off
chcp 65001 >nul
echo VPrinter 소프트웨어 IP 프린터를 제거합니다...
"%~dp0vprinter.exe" -uninstall-printer "VPrinter Color Laser PS"
echo.
echo 완료되었습니다.
pause
