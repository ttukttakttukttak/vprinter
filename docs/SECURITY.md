# 보안 안내 및 방화벽 설정

이 문서는 VPrinter의 보안 설계와 안전한 운영을 위한 권장 설정을 설명합니다.

---

## 1. 기본 보안 보호 장치

### 관리 웹 대시보드 (`internal/webui`)

- 기본값으로 로컬 루프백(`127.0.0.1:9180`)에만 바인딩됩니다.
- **DNS Rebinding 방어**: 허용된 `Host`(`127.0.0.1`, `localhost`, `::1`, 실제 바인드 호스트) 외의 요청을 `403 Forbidden`으로 차단합니다.
- **CSRF / Cross-Origin 방어**: `/api/` 요청에 대해 `Origin`, `Sec-Fetch-Site`를 검증하며, 상태 변경 메서드(`POST`, `PUT`, `DELETE`, `PATCH`)에는 `X-VPrinter-Request: 1` 커스텀 헤더가 필수입니다.
- **보안 응답 헤더**: `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, `Content-Security-Policy: frame-ancestors 'none'`을 부여합니다.
- **경로 허용 목록(Allowlist)**: `/api/system/open`은 설정된 저장 폴더(하위 경로 포함) 또는 변환 기록의 출력 파일만 열 수 있습니다.
- **요청 크기 제한**: 모든 JSON API 요청 본문은 최대 `2 MiB`로 제한됩니다.
- **XSS 완화**: 대시보드 HTML에서 동적 문자열을 이스케이프 처리하고, 인라인 이벤트 핸들러에 사용자 문자열을 직접 삽입하지 않습니다.

### 변환 파이프라인 (`internal/converter`, `internal/config`)

- Ghostscript와 GhostPCL 모두 `-dSAFER` 모드로 실행하여 PostScript/PCL 입력이 임의 파일에 접근하거나 외부 명령을 실행하지 못하도록 제한합니다.
- 입력 PDF는 `-f` 옵션으로 명시적으로 전달합니다.
- 설정에서 지정할 수 있는 `ghostscript_exe`, `ghostpcl_exe`는 허용된 실행 파일 이름 패턴만 통과하도록 검증합니다.
- 세로 이미지 합본 시 총 픽셀 수 상한(`250,000,000 px`)과 JPEG 높이 상한(`65,000 px`)으로 과도한 메모리 사용을 방지합니다.

### Windows 프린터 관리 (`internal/winprinter`)

- 관리자 권한이 필요한 작업(프린터 등록/제거, 드라이버 설치, 포트 SNMP 수정, 스풀러 초기화)만 별도 임시 작업 파일을 통해 Windows UAC(`runas`)로 승격 실행합니다.
- PowerShell 문자열 이스케이프 시 ASCII 및 유니코드 단일 따옴표와 NUL 문자를 안전하게 처리합니다.
- 포트 이름의 경로 구분자(`\`, `/`, `..`) 및 제어 문자를 차단하고, `.inf` 확장자 및 TCP 포트 범위(`1~65535`)를 검증합니다.
- 파일 탐색기 열기(`/select,`)는 셸 문자열 조합 대신 직접 실행 인자로 전달합니다.

### 네트워크 수신 서버 & 저장 파일

- RAW(`9100`), LPD(`515`)는 리스너당 동시 연결 수를 `16`개로 제한하고, LPD 명령줄 길이(`8 KiB`) 및 단일 연결당 누적 데이터 크기(`512 MiB`)를 제한합니다.
- SNMP(`UDP 161`, 기본 꺼짐)는 응답 VarBind 개수를 최대 `16`개로 제한합니다.
- `config.json`(PDF 비밀번호가 포함될 수 있음), `history.json`, 캐시 PDF, `runtime_web_url.txt`는 `0600` 권한으로 저장됩니다.

---

## 2. `0.0.0.0:9100` / `0.0.0.0:515` 바인딩과 방화벽 권장 설정

VPrinter는 프린터별 **독립 루프백 IP(`127.24.x.y`)** 및 선택적 LAN IP 연결을 한 번에 수신하기 위해 기본값으로 `0.0.0.0:9100`과 `0.0.0.0:515`에 바인딩합니다.

- **내 PC에서만 사용할 경우 (권장)**:
  1. Windows Defender 방화벽에서 **인바운드** TCP `9100`, TCP `515`, UDP `161` 허용 규칙을 만들지 않거나 차단하세요.
  2. 독립 루프백 IP가 필요 없다면 대시보드의 **상세 변환 · 네트워크 설정** 탭에서 수신 주소를 `127.0.0.1:9100` / `127.0.0.1:515`로 변경할 수 있습니다.
- **내부 LAN에서 공유할 경우**:
  - Windows 방화벽 인바운드 규칙에서 원격 IP 주소 범위를 **신뢰하는 내부 서브넷**(예: 사설 네트워크)으로 제한하고, 공인 인터넷에 직접 노출하지 마세요.
- **SNMP 응답기(`UDP 161`)**:
  - 필요할 때만 활성화하세요. 기본값은 비활성화(`false`)입니다.

---

## 3. 보안 취약점 제보

보안 취약점을 발견한 경우 공개 이슈 대신 저장소의 **GitHub Security Advisories** (Private Vulnerability Reporting) 기능을 통해 제보해 주세요.
