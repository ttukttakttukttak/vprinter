@echo off
chcp 65001 >nul
echo 실제 프린터 드라이버 기반 VPrinter 소프트웨어 IP 프린터(127.0.0.1:9100)를 구성합니다...
"%~dp0vprinter.exe" -install-printer "VPrinter Color Laser PS" -ip 127.0.0.1 -port 9100 -protocol RAW
echo.
echo 완료되었습니다. Windows 인쇄 대화상자에서 'VPrinter Color Laser PS'를 선택해 인쇄하세요.
echo 인쇄물을 PDF나 JPG 이미지로 변환하려면 vprinter.exe가 실행 중(시스템 트레이 상주)이어야 합니다.
pause
