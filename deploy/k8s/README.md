# Kubernetes에 levyan 배포하기 (운영자)

이 디렉터리는 levyan의 **참조 배포**입니다. 매니페스트를 kustomize base로 두고, 실제 배포는 그 위에 얹는 **오버레이**로 합니다. loft의 `deploy/k8s`와 같은 방식입니다.

```yaml
resources:
  - github.com/lesomnus/levyan//deploy/k8s?ref=<커밋>   # 브랜치가 아니라 커밋으로 고정합니다
```

## 무엇이 있나

| | |
| --- | --- |
| `levyan` Deployment | 파드 하나에 컨테이너 셋이 있습니다. `migrate`(init 컨테이너, `levyan migrate`), `levyan`(`levyan serve`, gRPC 50051), `levyan-admin`(운영자 진입점, 8081)입니다 |
| `levyan` Service | 50051 하나입니다. 제품이 키를 들고 부르는 곳이고, 흐름 미터의 OTLP도 같은 포트로 받습니다 |
| NetworkPolicy `levyan` | 네트워크로는 50051만 받습니다. 운영자 진입점에는 네트워크로 아무것도 닿지 않습니다 |
| ConfigMap `levyan` | `config.yaml`입니다. 모든 프로세스가 `--config`로 읽습니다 |

볼륨은 없습니다. levyan이 지키는 것은 모두 DB에 있습니다. 감사 기록의 보관소(`audit.archive`)를 두려면 오버레이가 볼륨을 붙입니다.

**Secret도 없습니다.** 오버레이가 같은 이름으로 만들어 넣습니다. base에 Secret이 있으면 오버레이의 것과 이름이 부딪혀 빌드가 되지 않습니다.

파드는 `restricted` Pod Security를 통과합니다. root가 아닌 사용자(65532)로 돌고, 루트 파일 시스템은 읽기 전용이며, 권한은 모두 내려놓고, 서비스 계정 토큰도 받지 않습니다.

## 오버레이가 가져올 것

1. **namespace.** `pod-security.kubernetes.io/enforce: restricted` 라벨을 권합니다.
2. **Secret.** 앞의 셋은 늘 두고, 뒤의 둘은 그것을 쓰는 배포만 둡니다.

   | Secret | 키 | 내용 | 만드는 법 |
   | --- | --- | --- | --- |
   | `levyan` | `db-dsn` | levyan의 DB 주소. 예: `postgres://levyan:…@db:5432/levyan?sslmode=require` | |
   | `levyan-keys` | `digest.key` | 감사 기록이 행마다 남기는 지문(HMAC)의 키. `levyan trail rows`가 이것으로 DB에서 직접 바뀐 행을 찾습니다. 잃으면 이전 지문을 검증할 수 없으니 **백업에 함께 넣되 DB 백업과는 따로** 둡니다 | `openssl rand -base64 32` |
   | `levyan-admin` | 운영자 이름마다 파일 하나(`operator`) | 운영자 키, 32자 이상. 운영자를 더하면 `admin.keys`에도 이름을 더합니다 | `openssl rand -hex 32` |
   | `levyan-roster` (roster를 쓸 때) | `key` | levyan이 roster를 부르는 키. 배포 키(`rk_…`, `auth.roster.directory`와 함께)나 디렉터리의 키(`rt_…`)입니다. roster 운영자가 `deploy/roster/app.yaml`로 levyan을 설치하고 만듭니다(루트 README의 "지불자"에 roster의 명령이 있습니다) | roster 운영자 |
   | `levyan-paddle` (MoR을 쓸 때) | `api_key`, `webhook_secret` | Paddle의 API 키와 알림 대상의 비밀. 둘 다 Paddle이 한 번만 보여 줍니다. 웹훅을 받지 않는 배포는 `webhook_secret`을 두지 않습니다 | Paddle 대시보드 |

   base는 `levyan-roster`와 `levyan-paddle`을 세 컨테이너(`migrate`, `levyan`, `levyan-admin`)의 `/run/secrets/levyan-roster/`와 `/run/secrets/levyan-paddle/`에 붙이고, `config.yaml`의 주석이 그 경로를 가리킵니다. 셋 모두 서버를 짓고, roster가 있는 서버는 지을 때 그 키를 읽기 때문입니다(`migrate`도). 둘 다 `optional`이므로 roster나 MoR을 쓰지 않는 배포는 그 Secret을 두지 않을 뿐, 오버레이에서 패치할 것이 없습니다.

3. **설정.** base의 `config.yaml`을 복사해 채우고 바꿔 끼웁니다.

   ```yaml
   configMapGenerator:
     - name: levyan
       behavior: replace
       files:
         - levyan.yaml=config.yaml
   ```

   채울 것은 텔레메트리(`otel:`)와, 정해지면 감사 기록의 보존 기간(`audit.retain`, `audit.by`)입니다. 보존 기간이 없으면 감사 기록은 지워지지 않습니다. 돈의 기록이니 배포가 보존을 정하기 전까지는 그게 맞습니다. roster를 쓰면 `auth:` 블록의 주석을 풀어 roster의 주소와 디렉터리(alias나 id)를 적습니다. 키는 위 2의 `levyan-roster`입니다.

4. **NetworkPolicy 좁히기.** `from`을 levyan을 부르는 제품의 파드로 좁힙니다. 키가 제품을 알아보지만, 네트워크가 그 앞의 두 번째 벽입니다.

   ```yaml
   patches:
     - target: { kind: NetworkPolicy, name: levyan }
       patch: |-
         - op: add
           path: /spec/ingress/0/from
           value:
             - namespaceSelector:
                 matchLabels: { kubernetes.io/metadata.name: loft }
               podSelector:
                 matchLabels: { app.kubernetes.io/name: loft }
   ```

5. **MoR(Paddle)을 쓸 때.** `config.yaml`의 `mor:` 블록을 채우고 `levyan-paddle` Secret을 만듭니다. base가 그것을 `/run/secrets/levyan-paddle/`에 붙입니다(위 2). 그 MoR 채널의 수금이 시작하는 때(`invoices.mor.live_from`, RFC 3339, 예: `2026-12-01T00:00:00+09:00`)도 함께 적습니다. 없으면 levyan은 뜨지 않습니다. 그 전에 끝난 기간의 초안은 그림자로 닫혀 청구되지 않으므로, 지금이나 그 뒤의 때로 둡니다. 웹훅을 받으려면 두 번째 리스너(`server.http.addr`, 예: `:8080`)를 열고, 그 포트를 Service와 NetworkPolicy에 더하고, Paddle이 닿는 입구에서 `POST /webhooks/mor/paddle`만 그리로 보냅니다. `server.tls`를 적었다면 이 포트도 TLS이므로 입구가 `https`로 부르게 하고, `client_ca`까지 적었다면 입구가 클라이언트 인증서를 내거나 `client_cert_optional: true`를 둡니다. Paddle이 닿지 않는 배포(스테이징)는 웹훅 비밀을 적지 않습니다. 그러면 levyan이 1분마다 Paddle의 이벤트 목록을 읽습니다. 그때 파드는 Paddle의 API(`sandbox-api.paddle.com` 또는 `api.paddle.com`)로 나갈 수 있어야 합니다.

6. **이미지 고정.** `images:`에서 digest로 고정합니다. CI가 main에서 올린 `ghcr.io/lesomnus/levyan:edge`의 digest와 그 revision 라벨을 확인하고 씁니다.

## 운영자 진입점

운영자 진입점은 네트워크로 닿지 않습니다. 파드 안에서 부릅니다.

```sh
kubectl exec deploy/levyan -c levyan-admin -- \
  levyan-admin --key '${file:/run/secrets/levyan-admin/operator}' product ls
```

또는 `kubectl port-forward deploy/levyan 8081`로 열고, 자기 자리에서 `levyan-admin --url http://127.0.0.1:8081 --key …`로 부릅니다.

처음 할 일은 이렇습니다. 플래그는 인자보다 앞에 둡니다.
1. 제품을 만듭니다: `product add --name Loft --yes loft`
2. 시간대·채널·통화를 정합니다: `product configure --zone Asia/Seoul --channel mor --currency KRW --yes loft` (국내 결제 계정의 기본인 MoR과 원. 가격도 그 채널과 통화로 둡니다)
3. 키를 발급합니다: `key issue --alias … --yes loft`. 키는 마지막 줄에 **한 번만** 나옵니다. 바로 제품 쪽 Secret에 넣습니다.

## 새 버전

이미지의 digest를 바꾸고 `kubectl apply -k`합니다. `Recreate`이므로 이전 파드가 내려간 뒤에 새 파드의 init 컨테이너가 마이그레이션합니다. 그 사이 몇 초 끊깁니다. 제품은 다시 보내는 것을 전제로 만들어져 있습니다(계량 값은 멱등입니다).

이전 파드가 어떻게 멈추는지는 아래 "멈출 때"에 있습니다.

바뀐 Secret 파일이 있으면 **`apply -k`보다 먼저** 적용합니다. 새 설정이 아직 없는 파일을 가리키면 파드가 뜨지 않습니다.

## 멈출 때

Kubernetes가 파드를 내리며 보내는 `SIGTERM`을 `levyan`과 `levyan-admin`이 모두 받아, 하던 일을 끝내고 스스로 끝납니다(종료 코드 0). Ctrl-C도 같습니다. 두 컨테이너는 동시에 신호를 받고 따로 멈춥니다.

| 순서 | 하는 일 | 길어야 |
| --- | --- | --- |
| 1 | 새 호출을 받지 않습니다. 이미 열린 gRPC 연결로 온 새 호출에는 `Unavailable`로 답하고, 제품은 다음 프로세스에 다시 보냅니다. 답하고 있던 호출은 gRPC든 HTTP 리스너든 운영자 진입점이든 끝까지 답합니다. 제품이 권한을 받아 보는 스트림(`GrantService/Watch`)은 스스로 끝나지 않으므로 **제품이 하나라도 붙어 있으면 늘 5초를 다 씁니다** | 5초 |
| 2 | 그래도 열려 있는 것을 끊고, 끊긴 호출이 끝나기를 기다립니다 | 1초 |
| 3 | 접속기록에 쓰려고 모아 둔 것을 한 번 더 씁니다. DB가 답하지 않으면 잃고, 몇 행인지 로그에 남깁니다 | 2초 |
| 4 | DB, 브로커, roster와의 연결을 돌려줍니다 | 0.5초 |
| 5 | 마지막 로그와 trace를 수집기로 보냅니다 | 1초 |

모두 더해 **길어야 9.5초**입니다. `docker stop`은 10초, Kubernetes는 30초(`terminationGracePeriodSeconds`의 기본값)를 기다린 뒤 강제로 끝내므로 매니페스트에는 따로 적지 않았습니다. 오버레이에서 줄인다면 10초보다 짧게 하지 않습니다. 끊을 것이 없으면 답을 마치는 대로 끝납니다.

예외가 하나 있습니다. 로그를 모아 보내지 않게 했고(`otel`의 exporter에 `sending_queue: {enabled: false}`) 수집기가 답하지 않으면, 멈추며 남기는 로그 한 줄마다 exporter의 `timeout`(기본 10초)만큼 더 걸립니다. 1번의 5초는 첫 줄을 쓴 다음부터 세므로, 답하던 호출이 기다리는 시간은 줄지 않고 멈춤 전체가 그만큼 길어집니다. 모아 보내지 않게 한다면 exporter의 `timeout`을 멈출 때 기다릴 수 있는 만큼, 1초 정도로 적습니다. 기본값은 모아 보내는 것이고, 그때는 위의 5번이 전부입니다.

루프(기간 닫기, 수금, 대조 등)는 신호를 받는 순간 멈추고 리스를 돌려줍니다. 위의 1~3과 나란히 진행되므로 시간이 더해지지 않습니다. 끝내지 못한 일은 다음에 리스를 쥔 프로세스가 이어서 합니다. 청구는 보내기 전에 기록하므로, 보내고 답을 듣지 못한 시도는 채널에 물어본 뒤에만 다시 보냅니다. 계량 값은 모아 두지 않고 호출마다 DB에 쓰므로, 받았다고 답한 값은 멈춰도 남습니다.

로그에는 멈추기 시작할 때 `stopping: what is being answered is waited for`가, 5초가 지나 끊은 것이 있으면 `stopping: the grace ran out, and what was still open was cut`이 한 번씩 남습니다. 앞의 것만 있으면 모두 답한 것입니다.
