# 빌드 및 개발 가이드

## 요구 사항

- **Go**: `1.27.5` 이상 (`go.mod` 기준)
- **외부 의존성**: 순수 Go 표준 라이브러리만 사용 (`CGO_ENABLED=0` 지원)
- **런타임 변환 도구 (선택/테스트용)**:
  - Ghostscript (`gswin64c.exe` 또는 `gs`)
  - GhostPCL (`gpcl6win64.exe` 또는 `gpcl6`)

---

## 빌드 방법

### Windows GUI 빌드 (권장, 콘솔 창 없음)

```powershell
$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"
go build -trimpath -ldflags="-s -w -H=windowsgui" -o vprinter.exe ./cmd/vprinter
```

### Windows CLI 빌드 (디버깅 로그 확인용)

```powershell
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w" -o vprinter_cli.exe ./cmd/vprinter
```

### 네트워크 릴레이 빌드 (Linux / Docker)

```powershell
$env:CGO_ENABLED = "0"
$env:GOOS = "linux"
$env:GOARCH = "amd64"
go build -trimpath -ldflags="-s -w" -o vprinter-relay ./cmd/vprinter-relay
```

---

## 아이콘 및 Windows 리소스 재생성

아이콘 이미지나 애플리케이션 매니페스트(DPI 인식 등)를 변경한 경우 다음 명령으로 리소스를 재생성합니다.

```powershell
go run ./cmd/genrsrc
```

생성되는 파일:

- `vprinter.ico`
- `internal/webui/favicon.ico`
- `internal/webui/icon.png`
- `cmd/vprinter/rsrc_windows_amd64.syso` (Go 빌드 시 자동 포함됨)

---

## 테스트 및 정적 검사

```powershell
# 코드 포맷 확인 및 자동 정리
gofmt -l .
gofmt -w .

# 정적 분석
go vet ./...

# 전체 테스트 실행
go test -v ./...
```

---

## 보조 배치 스크립트

저장소 루트에 포함된 배치 파일은 `vprinter.exe`와 같은 폴더에 두고 사용합니다.

- `install_printer.bat`: `VPrinter Color Laser PS` 프린터를 `127.0.0.1:9100` (RAW) 포트로 등록
- `uninstall_printer.bat`: `VPrinter Color Laser PS` 프린터 및 미사용 VPrinter 포트 제거
