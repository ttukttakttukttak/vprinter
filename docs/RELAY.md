# 네트워크 릴레이 서버 (`vprinter-relay`) 가이드

`vprinter-relay`는 **원격 서버나 공유기/VPN 게이트웨이**에서 TCP `9100`(RAW) 또는 `515`(LPR/LPD) 인쇄 트래픽을 중계해 주는 경량 Go 프록시입니다.

기본 `auto` 모드에서는 접속한 클라이언트(사설 IP/CGNAT 대역)의 동일 IP로 포트를 되돌려(반사) 연결하므로, 여러 PC가 하나의 릴레이 주소를 프린터 IP로 지정하면서도 각자 자기 PC의 VPrinter로 인쇄물을 받을 수 있습니다.

---

## GHCR 사전 빌드 이미지로 실행 (권장)

릴리스 태그(`v*`)가 푸시되면 GitHub Actions가 멀티아키텍처(`linux/amd64`, `linux/arm64`) 이미지를 GitHub Container Registry(GHCR)에 자동으로 게시합니다.

```bash
docker run -d \
  --name vprinter-relay \
  --network host \
  --restart unless-stopped \
  -e RAW_LISTEN=:9100 \
  -e LPD_LISTEN=:515 \
  -e TARGET_HOST=auto \
  ghcr.io/ttukttakttukttak/vprinter-relay:latest
```

---

## Docker Compose로 직접 빌드·실행

`cmd/vprinter-relay/Dockerfile`은 멀티스테이지 빌드를 사용하므로 별도 바이너리 사전 빌드 없이 바로 실행할 수 있습니다.

```bash
cd cmd/vprinter-relay
docker compose up -d --build
```

로그 확인:

```bash
docker compose logs -f
```

---

## 환경 변수 설정

| 변수명 | 기본값 | 설명 |
| --- | --- | --- |
| `RAW_LISTEN` | `:9100` | RAW/JetDirect 수신 주소 (`off` 또는 빈 문자열로 비활성화) |
| `LPD_LISTEN` | `:515` | LPR/LPD 수신 주소 (`off` 또는 빈 문자열로 비활성화) |
| `TARGET_HOST` | `auto` | 전달 대상 호스트. `auto`이면 접속한 클라이언트의 IP로 반사 |
| `TARGET_RAW_PORT` | `9100` | 대상 RAW 포트 |
| `TARGET_LPD_PORT` | `515` | 대상 LPD 포트 |
| `DIAL_TIMEOUT` | `5s` | 대상 연결 타임아웃 (`time.ParseDuration` 형식) |
| `ALLOW_PUBLIC_REFLECT` | `false` | `auto` 모드에서 공인 IP 반사 허용 여부 (보안상 기본 `false` 권장) |
| `MAX_CONNS` | `64` | 리스너당 최대 동시 연결 수 (`1~4096`) |

---

## 보안 주의사항

- `auto` 모드는 기본적으로 **루프백, 미지정, 링크-로컬, 멀티캐스트, 릴레이 자신의 로컬 IP**를 거부하여 반사 루프를 방지합니다.
- `ALLOW_PUBLIC_REFLECT=true`는 신뢰할 수 있는 방화벽/접근 제어 뒤에 있을 때만 사용하세요.
- `network_mode: host`는 클라이언트의 실제 출발지 IP를 보존하기 위해 필요합니다.
