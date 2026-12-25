# VPrinter 아키텍처 및 소프트웨어 IP 프린터 설계 문서

본 문서는 **실제 제조사 PostScript(PS) / PCL 프린터 드라이버**와 **Windows 표준 TCP/IP 포트**를 결합하여 소프트웨어적으로 네트워크 IP 프린터를 구성하고, 수신된 인쇄 스트림을 PDF 및 고화질 이미지(JPG/PNG/TIFF)로 변환하는 `vprinter`의 내부 구조를 설명합니다.

---

## 1. 전체 동작 파이프라인

```mermaid
---
config:
  flowchart:
    padding: 20
    wrappingWidth: 320
  themeVariables:
    fontFamily: "'Malgun Gothic', 'Apple SD Gothic Neo', 'Noto Sans KR', sans-serif"
    fontSize: "13px"
---
flowchart TD
    A["1. 사용자 응용 프로그램<br/>(브라우저, 한글, MS Office 등)"]
    B["2. Windows Print Spooler<br/>+ 실제 PS / PCL 드라이버"]
    C["3-A. tcpserver (RAW / TCP 9100)"]
    D["3-B. lpdserver (LPR/LPD / TCP 515)"]
    E["3-C. snmpserver (UDP 161, 선택)"]
    F["winprinter<br/>원본 문서명 캡처 및 수신 IP → 프린터 매칭"]
    G["pjl<br/>UEL/PJL 파싱 및 PS / PCL-XL / PCL5 / PDF 자동 판별"]
    H["4. converter<br/>Ghostscript / GhostPCL -dSAFER → 1차 벡터 PDF"]
    I["후처리 및 출력<br/>(PDF / 이미지 PDF / JPG / PNG / TIFF / BMP / ZIP / 세로 합본)"]
    J["중간 PDF 캐시 (최근 30건)<br/>웹 UI 미리보기 및 무인쇄 재변환"]

    A --> B
    B -->|"RAW (TCP 9100)"| C
    B -->|"LPR/LPD (TCP 515)"| D
    B -.->|"상태 조회 (UDP 161)"| E
    C --> F
    D --> F
    F --> G
    G --> H
    H --> I
    H --> J
```

| 단계 | 구성 요소 | 주요 동작 |
| --- | --- | --- |
| **1. 인쇄 요청** | 사용자 응용 프로그램 | 일반 네트워크 프린터와 동일하게 구성된 IP 프린터를 선택해 인쇄 |
| **2. 스풀 · 렌더링** | Windows Print Spooler + 실제 드라이버 | 문서를 PostScript(`.ps`) 또는 PCL5/PCL-XL로 렌더링하고 HP PJL 헤더/푸터를 붙여 Windows 표준 TCP/IP 포트(`127.0.0.1` / `127.24.x.y` / LAN IP)로 전송 |
| **3. 다중 프로토콜 수신** | `tcpserver` | RAW `9100` 디스크 스풀링 및 양방향 `@PJL INFO/ECHO` 응답 |
| | `lpdserver` | RFC 1179 제어 파일(`cfA`) · 데이터 파일(`dfA`) 수신 |
| | `snmpserver` | UDP `161` Host-Resources Printer MIB 온라인(`Idle`) 응답 |
| | `winprinter` | 스풀러 원본 유니코드 문서명 캡처 및 수신 IP → 프린터 매칭 |
| | `pjl` | UEL/PJL 파싱 및 `PS` / `PCL-XL` / `PCL5` / `PDF` 자동 스니핑 |
| **4. 변환 · 후처리** | `converter` | Ghostscript / GhostPCL(`pdfwrite`, `-dSAFER`)로 1차 벡터 PDF 생성 후 프린터별 매핑 프로필 또는 활성 프로필 적용 |
| | 후처리 | 색상 변환(컬러/그레이스케일/흑백), 회전, 암호화, 메타데이터 정리 |
| | 최종 출력 | PDF, 이미지 PDF, PDF+JPG 동시 저장, JPG/PNG/BMP/TIFF(4x 안티앨리어싱 + JPEG 품질 제어), 다중 페이지(개별 / 세로 합본 / 폴더 / ZIP) |
| | 캐시 · 재변환 | 최근 30건 중간 PDF 캐시를 보관해 웹 UI 미리보기 및 무인쇄 즉시 재변환 제공 |

---

## 2. 모듈 구성

### 실행 바이너리 및 유틸리티 (`cmd/`)

- `cmd/vprinter/main.go`: 단일 인스턴스 제어, UAC 승격 워커(`-admin-action`), 서버 기동 및 시스템 트레이 연결
- `cmd/vprinter-relay/main.go`: LAN/VPN 환경에서 원격 클라이언트의 RAW(9100)/LPD(515) 연결을 클라이언트 자신의 프린터 서버로 반사(또는 고정 대상 호스트로 전달)하는 경량 TCP 릴레이
- `cmd/genrsrc/main.go`: 멀티 해상도 아이콘(`vprinter.ico`, `icon.png`) 및 Windows AMD64 COFF 리소스(`cmd/vprinter/rsrc_windows_amd64.syso`, `RT_ICON` + `RT_GROUP_ICON` + High-DPI `RT_MANIFEST`) 생성기

### 내부 패키지 (`internal/`)

- `internal/config`: 다중 프로필, 프린터/IP별 프로필 바인딩(`PrinterProfiles`), 파일명 템플릿, 캐시 수명 관리, 변환 도구 실행 파일명 검증(`ValidateToolPath`)
- `internal/winprinter`:
  - 설치된 드라이버의 `.ppd` / `PS5UI.DLL` / `.gpd` / `UNIDRVUI.DLL` 분석 기반 `PS` / `PCL` 자동 판별
  - Windows 내장 PS/PCL 드라이버 설치 및 외부 `.inf` 패키지(`pnputil`) 등록
  - 표준 TCP/IP 포트(`RAW` 9100, `LPR` 515) 생성, 포트 `SNMP Enabled` 보정, `ShellExecuteExW("runas")` UAC 승격
  - `Win32_Printer.PrintTestPage` 실제 드라이버 시험 인쇄, 폴더/파일 네이티브 대화상자, `띵똥` WAV 합성 알림음
- `internal/tcpserver`: IPv4 `0.0.0.0:9100` 수신, 동시 연결 제한(`16`), 양방향 PJL 응답, 수신 IP 기반 프린터 매칭, 변환/재변환/병합 조율
- `internal/lpdserver`: RFC 1179 LPR/LPD(`0.0.0.0:515`) 프로토콜 서버 (동시 연결·명령줄 길이·누적 데이터 크기 제한 포함)
- `internal/snmpserver`: RFC 1157 / RFC 3805 Printer MIB(`hrDeviceStatus=running`, `hrPrinterStatus=idle`) 응답기 (응답 VarBind 개수 상한 `16`)
- `internal/pjl`: UEL 및 `@PJL` 헤더 파서, PostScript `%%Title:`(UTF-16/UTF-8/CP949 Hex·Octal) 복원
- `internal/converter`: Ghostscript/GhostPCL(`-dSAFER` 적용) 래퍼, 이미지 PDF 패키저(`imgpdf.go`), 순수 Go 세로 이미지 스티처·ZIP 번들러·페이지 수 계산기(`imgstitch.go`)
- `internal/tray`: 순수 Go Win32 `Shell_NotifyIconW` 시스템 트레이, 메모리 아이콘 렌더링, 컨텍스트 메뉴, 풍선 알림
- `internal/webui`: `//go:embed` 단일 파일 한국어 대시보드 및 REST API

---

## 3. 보안 계층 요약

- **로컬 웹 대시보드 보호**: 기본 `127.0.0.1:9180` 바인딩, `Host` 검증(DNS Rebinding 차단), `Origin`/`Sec-Fetch-Site` 및 `X-VPrinter-Request: 1` 헤더 검증(CSRF 차단), JSON 본문 크기 제한(`2 MiB`), 보안 응답 헤더 적용
- **파일 열기 허용 목록**: `/api/system/open`은 설정된 저장 폴더(하위 포함)와 변환 기록의 출력 파일만 열도록 제한
- **변환기 샌드박싱**: Ghostscript 및 GhostPCL 모두 `-dSAFER` 플래그와 `-f` 입력 지정으로 실행하며, 설정에서 지정한 실행 파일명은 `ValidateToolPath`로 검증
- **설정 파일 권한**: `pdf_password`가 포함될 수 있는 `config.json`, `history.json`, 캐시 PDF, 런타임 URL 파일은 `0600` 권한으로 저장
- **네트워크 리소스 보호**: RAW/LPD/릴레이의 동시 연결 수 제한, LPD 라인/누적 페이로드 상한, SNMP VarBind 상한, 이미지 세로 합본 픽셀 수 상한(`250M px`)
- 자세한 내용은 [보안 안내 및 방화벽 설정](SECURITY.md)을 참고하세요.
