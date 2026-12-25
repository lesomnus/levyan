# levyan

payday 앱의 tenant가 쓴 만큼 요금을 매겨 청구하는 서비스다. 미터, 가격, 청구서, 결제를 다루며, 그 자신이 자기 DB를 가진 [payday](https://github.com/lesomnus/payday) 앱이다. 처음 과금할 제품은 [loft](https://github.com/lesomnus/loft)다.

왜 이렇게 생겼는지는 [docs/design.md](docs/design.md)에 있다. 목표와 결정은 levyan#1, 구현 계획은 그 하위 이슈에 있다.

## 지금 있는 것

- **가격표.** 제품, 미터 정의, 가격 버전. 가격은 고치지 않고 새 버전을 낸다. 어느 기간에 어느 버전이 적용되는지 답한다. 보존 기간 미터는 구간마다 요금을 둔다.
- **호출자.** 제품은 서비스 키로 부르고 자기 tenant만 본다. 운영자는 따로 된 바이너리로 들어온다.
- **금액 계산.** 통화의 최소 단위 정수로, 무료량을 빼고, 끝에서 한 번 내림한다. 통화가 다른 금액은 더하지 않는다.
- **계량.** 제품이 보낸 보유량(읽은 값)과 흐름(OpenTelemetry 누적 Sum)을 바뀌지 않는 원장에 남긴다. 같은 값이 두 번 와도 한 행이고, 같은 시각에 다른 값이 오면 거부하고 로그에 남긴다. 이미 닫힌 기간에 대한 늦은 값도 받아서 정정 대상으로 표시한다. 와야 할 보유량이 오지 않으면 경보를 낸다.
- **금액 계산과 기간 닫기.** 기간은 제품의 zone에서의 달력 월이다. 기간이 끝나고 유예(48시간)가 지나면 닫고, 워크스페이스마다 내역(Statement)을 쓴다. 내역은 바꾸지 않는다. 늦은 값은 다음 내역의 정정 줄이 된다. 제품은 지금 기간의 사용량과 예상 금액, 그리고 내역을 읽는다.
- **권한 부여.** 워크스페이스마다 Grant(키, 값, 유효 기간)를 주고, payday의 `GrantService`로 제품에게 스트림과 목록을 준다. 제품은 자기 DB에 사본을 두고 검사한다. 운영자는 손으로 주고 끝낸다. 끝이 없는 Grant는 7일 앞까지 유효하고 루프가 갱신한다.
- **요금제.** 운영자가 이름 붙인 Grant의 묶음을 만들고 워크스페이스에 배정한다. 배정하지 않은 워크스페이스는 제품의 처음 요금제를 따른다. 요금제를 바꾸면 그 요금제의 모든 워크스페이스에 바로 적용된다. 요금은 정하지 않는다.
- **청구서와 결제 원장.** 기간이 닫히면 결제 계정마다 청구서 하나에 그 결제 계정이 낸 워크스페이스의 내역을 모은다. 채널이 받는 최소 금액보다 작으면 다음 기간으로 넘긴다. 확정한 청구서는 고치지 않고, 되돌리는 것은 정정 청구(정정, 환불, 취소)다. 돌려줄 것은 결제 계정의 크레딧이 되어 다음 청구서에서 먼저 쓴다. 돈을 움직이는 시도는 모두 결제 원장에 남고, 보내기 전에 기록한다. 응답이 오지 않은 시도는 채널에 물어본 뒤에만 다시 보낸다. 판매자 채널(levyan이 파는 채널)의 청구서는 법적 청구서라 번호를 매기고 세금을 따로 적는다.
- **연체, 유예, 제한.** 청구가 실패하면 거절의 종류마다 정책 표의 행을 따른다. 일정대로 새 시도로 다시 청구하고, 결제 계정이 다시 수금할 수 있게 되면 바로 청구한다. 유예가 끝나면 그 청구서의 워크스페이스를 제한하고(`<제품>.restricted`), 더 시도할 것이 없으면 회수 불가로 둔다. 첫 실패 60일 뒤에도 결제되지 않았으면 읽기 전용으로 둔다(`<제품>.readonly`). 결제되면 둘 다 풀린다. 지불자 없는 워크스페이스도 같은 표의 행을 따른다.
- **결제 계정과 지불자.** 지불자는 roster 계정이고 결제 계정으로 낸다. 워크스페이스는 만든 사람이 내고, 다른 계정이 받아들이면 다음 기간부터 그 계정이 낸다. 내역은 지불자의 결제 계정의 채널과 통화로 매기고(국내 결제 계정은 기본이 MoR과 원이다), 지불자마다 먼저 연결된 3개의 워크스페이스만 무료량을 받는다. 지불자 없이 30일이 지난 워크스페이스는 제한된다. 지불자의 호출은 앱이 사용자를 대신해서 보내고, levyan은 roster에 그 계정의 상태를 묻는다.
- **워크스페이스의 생애 사건.** 제품이 워크스페이스를 닫고, 되돌리고, 파기한 것을 알린다. 닫혀 있는 동안은 청구하지 않다가(값은 받아 둔다), 되돌리면 닫혀 있던 구간까지 청구한다. 파기로 끝난 닫힘은 청구하지 않는다. 파기하면 그 시각에 끝난다. 마지막 값은 그때까지만 말하고, 그 뒤의 값은 거부하며, 지불자의 연결은 끝난다. 늦게 온 사건, 그리고 이미 닫힌 기간에 시작한 닫힘을 끝낸 복원은 다음 내역에서 정정된다.
- **혜택과 크레딧.** 운영자가 워크스페이스에 기간마다의 추가 무료량(예: 자산 +500)과 사용량 크레딧(예: 자산·월 10,000)을 주고, 워크스페이스나 결제 계정에 금액 크레딧(만료가 있는 돈)을 준다. 추가 무료량은 가격의 무료량에 더해 그 기간에 효력이 있던 몫만큼 매기고, 무료량을 넘는 청구량은 사용량 크레딧에서 먼저 빼며, 금액 크레딧은 청구서를 확정할 때 만료가 빠른 것부터 합계에서 먼저 뺀다. 만료되면 남은 것을 원장의 행으로 뺀다.
- **대조와 경보.** 하루에 한 번 levyan이 가진 것을 채널이 답하는 것과, 그리고 levyan 자신과 맞춰 본다. 결제 원장과 Paddle의 거래, 청구서와 결제 시도, 크레딧과 그 행, 내역과 청구서, Grant와 규칙, 그리고 오래 머문 상태(닫히지 않은 기간, 정하지 않은 초안, 알 수 없는 시도, 처리하지 않은 notice, 확인하지 않은 구독 사본, 빠진 계량)다. 어긋난 것은 하나씩 찾은 것(finding)으로 남기고, 로그와 게이지로 알린다. 돈은 움직이지 않는다. 바로잡는 것은 운영자의 명령이다.
- **MoR(Paddle)의 구독.** MoR 채널의 결제 계정은 지불자가 Paddle의 결제창에서 시작한 구독으로 수금한다. levyan은 결제창을 열고 끝내며, 구독의 사본을 Paddle API의 답으로만 만들고, 결제 계정이 지금 수금할 수 있는지(그리고 왜 아닌지)를 둔다. Paddle의 웹훅은 inbox에 담고, Paddle의 이벤트 목록도 같은 inbox로 끌어온다. 닫은 기간의 금액을 청구하는 것은 아직 없다(#9 다음).

앱이 할 일은 [docs/apps.md](docs/apps.md)에 있다.

## 두 바이너리

| | 무엇 | 어디서 |
| --- | --- | --- |
| `levyan` | 제품이 부르는 공개 바이너리. `serve`, `migrate` | `server.addr` (기본 `:50051`, gRPC) |
| `levyan-admin` | 운영자의 문(`serve`)과, 그 문에 묻는 명령들 | `admin.addr` (기본 `127.0.0.1:8081`, HTTP) |

`levyan`은 운영자 쪽 패키지를 링크하지 않고, `levyan-admin`도 공개 바이너리의 문을 링크하지 않는다. `go test ./cmd/levyan`이 `go list -deps`로 이를 확인한다. `admin.addr`는 운영자의 네트워크에만 연다.

## 실행

Go 1.27이 필요하다. 개발할 때는 SQLite 파일(`levyan.db`)을 쓴다.

```sh
go run ./cmd/levyan migrate             # DB를 이 빌드의 모양으로
go run ./cmd/levyan config env          # 설정할 수 있는 환경 변수 전부
```

운영자 키를 만들고, 키 파일을 가리키게 한다. 키는 32자 이상이고, 설정에는 키 자체가 아니라 `${file:…}`나 `${env:…}` 참조를 쓴다.

```sh
openssl rand -hex 32 > ~/.config/levyan-dev.key
export LEVYAN_ADMIN_KEYS="dev=\${file:$HOME/.config/levyan-dev.key}"

go run ./cmd/levyan-admin serve &       # 운영자의 문, 127.0.0.1:8081
go run ./cmd/levyan serve &             # 제품이 부르는 곳, :50051
```

둘 다 Ctrl-C나 `SIGTERM`(`docker stop`, Kubernetes)을 받으면 답하던 호출을 마치고 끝난다. 열린 스트림이 있으면 5초를 기다렸다가 끊고, 길어야 9.5초 안에 끝난다. 순서와 이유는 [deploy/k8s/README.md](deploy/k8s/README.md)의 "멈출 때"에 있다.

### 가격표 다루기

운영자의 명령은 설정을 읽지 않는다. 문의 주소(`--url`, `LEVYAN_ADMIN_URL`)와 자기 키(`--key`, `LEVYAN_ADMIN_KEY`)만 있으면 된다. 바꾸는 명령은 `--yes`를 받아야 한다. 플래그는 인자보다 앞에 둔다.

```sh
export LEVYAN_ADMIN_KEY="\${file:$HOME/.config/levyan-dev.key}"
admin() { go run ./cmd/levyan-admin "$@"; }   # bash에서도 zsh에서도

admin product add --name Loft --yes loft
admin key issue --alias loft-dev --yes loft      # 키는 이때 한 번만 나온다

admin meter add --unit '{asset}' --kind stock --aggregation time_weighted_average \
  --name '활성 자산' --yes loft loft.assets.active
admin meter add --unit d --kind stock --aggregation last --unbounded-zero \
  --name '이력 보존 기간' --yes loft loft.history.retention_days

# 무료 100개, 그 뒤로 개당 50원. 2027-01-01부터. 국내 결제 계정의 기본인 MoR과 원으로.
admin price add --channel mor --currency KRW --included 100 --unit-price 50 \
  --effective 2027-01-01 --desc '처음 가격' --yes loft loft.assets.active

# 인상: 새 고객은 3월부터, 기존 고객은 5월부터(두 달 고지).
admin price add --channel mor --currency KRW --included 100 --unit-price 70 \
  --effective 2027-03-01 --existing 2027-05-01 --desc '인상' --yes loft loft.assets.active

# 보존 기간: 1년까지 0원, 3년까지 10,000원, 그 위(영원히 포함) 30,000원.
admin price add --channel mor --currency KRW \
  --band 365:0 --band 1095:10000 --band :30000 --effective 2027-01-01 --yes loft loft.history.retention_days

admin product show loft
admin price ls loft
admin price timeline --channel mor --currency KRW --since 2027-01-15 \
  --from 2027-01-15 --to 2027-07-01 loft loft.assets.active
```

가격 버전은 고칠 수 없다. 바꾸려면 새 버전을 낸다. 효력일은 지금보다 이를 수 없다.

가격은 결제 계정이 쓰는 채널과 통화마다 둔다(`payers.channels`, 아래의 지불자). 그 채널과 통화에 가격이 없는 결제 계정의 기간은 아무것도 매겨지지 않는다(0원).

### 제품이 부르는 API

제품은 `levyan.v1`을 부른다. `.proto`는 [api/levyan/v1](api/levyan/v1)에 있고, Go 앱은 그 모듈을 쓴다. 이 모듈은 gRPC와 protobuf만 요구하므로, 앱이 levyan의 payday 버전에 묶이지 않는다.

```sh
go get github.com/lesomnus/levyan/api@<commit>
```

```go
conn, err := grpc.NewClient(addr, creds)
books := levyanv1.NewPriceBookServiceClient(conn)
ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+key)
ms, err := books.ListMeters(ctx, &levyanv1.ListMetersRequest{})
```

curl로 보려면 HTTP 리스너를 연다(`server.http.addr`, `server.http.allow_web: true`). 같은 서버, 같은 interceptor, 같은 wall이다. `server.tls`를 적은 배포에서는 이 포트도 `https://`다.

```sh
curl -sX POST http://localhost:8080/levyan.v1.PriceBookService/ListMeters \
  -H 'Content-Type: application/json' -H 'Connect-Protocol-Version: 1' \
  -H "Authorization: Bearer $KEY" -d '{}'
```

### 계량: 보유량과 흐름

제품이 보내는 것은 두 가지다. 어느 쪽이든 제품의 서비스 키로 부르고, 자기 미터와 자기 워크스페이스에 대해서만 말할 수 있다.

**보유량**(자산 수, 저장량, 보존 기간)은 `levyan.v1.MeteringService/Record`로 보낸다. payday의 `meter.Reader`가 잰 값(`meter.Reading`)을 그대로 옮긴 것이고, 워크스페이스는 제품 쪽 payday tenant id의 정식 텍스트다.

```sh
curl -sX POST http://localhost:8080/levyan.v1.MeteringService/Record \
  -H 'Content-Type: application/json' -H 'Connect-Protocol-Version: 1' \
  -H "Authorization: Bearer $KEY" \
  -d '{"readings":[{"workspace":"<워크스페이스의 tenant id>","meter":"loft.assets.active",
       "dateMeasured":"2027-01-15T00:00:00Z","value":120,"unit":"{asset}"}]}'
```

답은 보낸 값마다 하나다. `OUTCOME_KEPT`는 새로 남긴 것, `OUTCOME_ALREADY`는 이미 같은 값이 있던 것, `OUTCOME_REFUSED`는 남기지 않은 것이다(이유는 `refusal`과 `why`). 거부는 값 하나씩이라 나머지는 남는다. 호출이 실패하면 아무것도 남지 않았으므로 그대로 다시 보내면 된다. `late`는 이미 닫힌 기간에 대한 값이라 다음 내역에서 정정된다는 뜻이다.

**흐름**(전송량, 호출 수)은 OpenTelemetry 누적 Sum으로, 같은 주소(`server.addr`)에 OTLP/gRPC로 보낸다. payday의 `docs/guide/meters.md` 7장 그대로다. 모니터링 파이프라인이 아니라 청구용 `MeterProvider`를 따로 둔다.

```go
exp, err := otlpmetricgrpc.New(ctx,
	otlpmetricgrpc.WithEndpoint("levyan:50051"),
	otlpmetricgrpc.WithHeaders(map[string]string{"authorization": "Bearer " + key}),
)
billing := sdkmetric.NewMeterProvider(
	sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp)),
	sdkmetric.WithResource(res), // service.name, 프로세스마다 service.instance.id
)
sent, err := billing.Meter("loft").Int64Counter("loft.transfer.bytes", metric.WithUnit("By"))
sent.Add(ctx, n, metric.WithAttributes(attribute.String(meter.TenantAttribute, tenant.String())))
```

받는 것은 미터 키로 이름 붙은, 단조 증가하는 누적 Sum의 정수 점뿐이다. 점마다 `payday.tenant`와 시작 시각이 있어야 하고, 단위는 미터의 것이어야 한다. 그 밖의 점은 하나씩 거부하고 OTLP의 partial success로 몇 개를 왜 거부했는지 알린다. 같은 점이 두 번 와도 한 번 센다.

**빠진 값.** `levyan serve`의 루프(`levyan.readings.gaps`)가 매시간, 최근 7일 안에 보유량을 보냈지만 36시간 넘게 보내지 않은 워크스페이스를 찾아 로그와 게이지 `levyan.readings.gaps`로 알린다. 기준은 `readings.gap`, `readings.recent`, `readings.every`로 바꾼다. 운영자는 바로 물을 수 있다.

```sh
admin gap ls                  # 모든 제품
admin gap ls --product loft
```

### 기간과 내역

제품의 조건을 정해야 기간을 닫는다. zone은 기간을 자르는 달력의 시간대이고, 채널과 통화는 결제 계정이 없는 워크스페이스의 내역을 매기는 기준이다.

```sh
admin product configure --zone Asia/Seoul --channel mor --currency KRW --yes loft
```

`levyan serve`의 루프(`levyan.periods.close`)가 끝난 지 `periods.grace`(기본 48시간)가 지난 기간을 닫는다. 운영자는 유예를 기다리지 않고 손으로 닫을 수 있다. 닫기를 두 번 해도 한 번 한 것과 같다.

```sh
admin period ls loft
admin period close --yes loft              # 지금까지 끝난 기간 모두
admin statement ls --workspace <id> loft   # 최근 기간부터
admin statement show <statement id>        # 줄마다 정확한 분수, 합계는 한 번 내린 값
```

내역에는 미터마다 줄이 있다. 줄에는 사용량, 무료량, 청구량, 가격 버전, 금액이 들어 있다. 이미 닫힌 기간에 대해 늦게 온 값이 있으면, 그 기간을 지금의 원장으로 다시 계산한다. 이미 청구한 것과 다르면 그 차이가 다음 내역의 정정 줄이 되고, 그 줄은 정정하는 기간을 가리킨다.

제품은 `levyan.v1.BillingService`로 읽는다.

```sh
curl -sX POST http://localhost:8080/levyan.v1.BillingService/GetUsage \
  -H 'Content-Type: application/json' -H 'Connect-Protocol-Version: 1' \
  -H "Authorization: Bearer $KEY" -d '{"workspace":"<워크스페이스의 tenant id>"}'
```

`GetUsage`는 지금 기간을 지금 닫는다면 내역이 무엇일지를 답한다. 각 미터의 최신 값이 기간 끝까지 이어진다고 보고 계산한 예상 금액이며, 닫기와 같은 계산이다. `ListStatements`와 `GetStatement`는 닫은 기간의 내역이다.

### 권한 부여

운영자는 워크스페이스에 손으로 Grant를 준다. 파일럿 고객과 계약 고객에게 쓴다. 워크스페이스는 제품 쪽 payday tenant id다. `--until`이 없으면 7일(`grants.horizon`) 앞까지 유효하고, `levyan serve`의 루프(`levyan.grants.renew`)가 반이 남을 때마다 갱신한다. trail에는 그 운영자가 남는다.

```sh
admin grant add --workspace <id> --on --source trial --desc '파일럿' --yes loft loft.export
admin grant add --workspace <id> --limit 20 --until 2027-06-30 --source contract --yes loft loft.seats
admin grant add --workspace <id> --limit 30 --replace --source contract --yes loft loft.seats  # 앞의 것을 이것의 시작에서 끝낸다
admin grant ls --workspace <id> loft
admin grant end --yes <grant id>
```

값은 `--on`, `--limit N`, `--unlimited` 중 하나다. 한도는 더할 양이 아니라 전체다. 빼앗는 것은 끝내는 것이다. 끝난 Grant는 48시간 동안 제품의 목록에 남고, 그 뒤에는 목록에서 빠진다(`grant ls --all`로 본다). 규칙이 준 Grant는 규칙의 것이라 운영자가 끝내지 않는다.

제품은 payday의 `payday.GrantService`(`Watch`, `List`)를 같은 주소에서 같은 키로 부른다. payday의 `entitle.Follower`가 그것으로 사본을 둔다([docs/apps.md](docs/apps.md)). levyan은 Grant의 변경을 늘 outbox에 쓰고, drain 루프(`payday.outbox`)가 broker로 낸다. 그래서 `watch.broker: none`으로는 시작하지 않는다.

### 요금제

요금제는 이름 붙인 Grant의 묶음이다. 워크스페이스마다 손으로 주는 대신 한 번 정해 두고 배정한다.

```sh
admin plan add --name 무료 --limit flux.quota.events=10000 --initial --yes flux free
admin plan add --name 프로 --on flux.files --limit flux.quota.events=100000 --unlimited flux.quota.boards --yes flux pro
admin plan assign --workspace <id> --yes flux pro
admin plan set --limit flux.quota.events=200000 --drop flux.files --yes flux pro   # 말하지 않은 것은 그대로다
admin plan ls flux
admin plan show flux pro                 # 배정된 워크스페이스까지
admin plan unassign --workspace <id> --yes flux
admin plan erase --yes flux pro
```

- `--initial`인 요금제는 배정하지 않은 모든 워크스페이스의 것이다. 제품에 하나뿐이라, 다른 것을 `--initial`로 하면 앞의 것은 아니게 된다. `plan set --not-initial`이면 없다. 요금제가 없는 워크스페이스는 규칙 `plans`가 아무것도 주지 않는다.
- 요금제를 바꾸면 그 요금제의 모든 워크스페이스에 바로 적용된다. 앞서 배정한 워크스페이스에 옛 내용이 남지 않는다.
- 손으로 준 Grant(`grant add`)가 효력이 있는 동안은 그 키에 요금제가 주지 않는다. 어느 쪽이 큰지는 보지 않는다. 끝나면 요금제의 것이 이어진다.
- `<제품>.restricted`와 `<제품>.readonly`는 요금제에 넣을 수 없다. 워크스페이스가 배정된 요금제와 `--initial`인 요금제는 지울 수 없다.
- 요금제에는 요금도 무료량도 없다. 청구는 요금제와 상관없이 미터의 가격이 정한다.

### 혜택과 크레딧

운영자는 워크스페이스에 추가 무료량과 사용량 크레딧을 주고, 워크스페이스나 결제 계정에 금액 크레딧을 준다(#43). 모두 이유(`--reason`)와 함께 쓰고, trail과 행에 그 운영자가 남는다. 앱이 무엇을 보여 주는지는 [docs/apps.md](docs/apps.md) 7장이다.

```sh
# 자산 무료량 +500, 2027년 4월까지. --from은 지금 열린 기간의 시작까지 거슬러 갈 수 있다.
admin allowance add --workspace <id> --quantity 500 --until 2027-05-01 --reason '2027 봄 프로모션' --yes loft loft.assets.active
admin allowance ls [--workspace <id>] [--all] loft
admin allowance end --reason '프로모션 종료' --yes <allowance id>    # 지금 끝난다. 그 전의 몫은 그대로다

# 자산·월 10,000, 기본 1년 뒤 만료. 무료량을 넘는 청구량을 먼저 여기서 뺀다.
admin pool grant --workspace <id> --quantity 10000 --reason '자산·월 프로모션' --yes loft loft.assets.active
admin pool ls [--workspace <id>] [--all] loft          # 닫힌 기간들이 쓰고 남은 양
admin pool expire --reason '프로모션 종료' --yes <pool id>   # 지금 열린 기간부터 쓰지 않는다

# 10만 원, 기본 1년 뒤 만료. 워크스페이스의 것은 그 워크스페이스의 줄에만 쓴다.
admin credit grant --workspace <id> --amount 100000 --reason '장애 보상' --yes loft
admin credit grant --billing-account <id> --amount 100000 --expires 2027-12-31 --reason '계약' --yes loft
admin credit ls [--workspace <id>] [--billing-account <id>] [--all] loft   # 남은 것, 만료가 빠른 것부터
admin credit expire --reason '잘못 줌' --yes <credit id>                  # 남은 것을 지금 뺀다
```

- 추가 무료량과 사용량 크레딧은 단위 가격의 미터에만 준다. 보존 기간처럼 구간 가격인 미터는 거부한다. 그 미터는 금액 크레딧으로 혜택을 준다.
- 추가 무료량과 사용량 크레딧은 닫기가 시작된 기간에 닿지 않는다. 그래서 닫힌 기간의 금액은 바뀌지 않는다.
- 사용량 크레딧은 효력이 있는 기간의 청구량을 통째로 덮는다. 기간마다 쓴 양은 그 기간의 내역(과 그 뒤의 정정 줄)에 남고, 늦은 값으로 다시 매겨도 다른 기간들이 남긴 것에서만 쓴다(두 번 쓰지 않는다).
- 금액 크레딧은 만료가 빠른 것부터 쓰고, 결제 계정의 잔액(돌려받을 돈)은 그 뒤에 쓴다. 만료 전에 시작한 기간의 청구서에는 만료 뒤에 확정되어도 쓴다(12월 31일에 만료되는 것은 1월 초의 12월 청구서를 낸다). 그것을 쓸 수 있는 청구서가 남지 않으면 `levyan.invoices.collect` 루프가 남은 것을 행(`EXPIRED`)으로 뺀다. `credit expire`는 바로 끝낸다. 무효나 정정 청구로 돌아오는 몫은 그것을 낸 크레딧으로 돌아간다.
- 워크스페이스의 크레딧 통화는 지금 그 워크스페이스를 내는 결제 계정의 통화(없으면 제품의 통화)이고, `--currency`로 말할 수 있다.

### 지불자

제품은 `levyan.v1.WorkspaceService`로 워크스페이스를 만든 사람(`Arrive`, 만든 사람이 따로 없으면 비운다), 떠난 계정(`Leave`), 지불자가 되어 달라고 한 계정(`Offer`)을 알리고, 지불자(`GetPayer`)를 묻는다. 지불자의 화면은 앱이 그리고, 앱이 사용자의 roster 계정을 `levyan-account` 헤더에 넣어 `levyan.v1.PayerService`를 대신 부른다.

```sh
curl -sX POST http://localhost:8080/levyan.v1.PayerService/ListBillingAccounts \
  -H 'Content-Type: application/json' -H 'Connect-Protocol-Version: 1' \
  -H "Authorization: Bearer $KEY" -H "levyan-account: <roster 계정 id>" -d '{}'
```

levyan은 그 계정이 roster에서 좋은 상태인지 매번 묻는다. 그래서 roster가 있어야 한다. 없으면 지불자의 호출은 모두 거부된다(FailedPrecondition).

```yaml
auth:
  roster:
    addr: "roster:50051"                          # roster의 data plane
    key: "${file:/run/secrets/levyan-roster/key}" # rk_… (directory와 함께) 또는 rt_…
    directory: loft                               # rk_일 때, 계정이 있는 roster tenant
payers:
  free: 3        # 지불자마다 무료량을 받는 워크스페이스 수
  channels:      # 결제 계정의 나라마다 채널과 통화. 적지 않은 키는 이 기본값이다
    KR: {channel: MOR, currency: KRW}
    default: {channel: MOR, currency: USD}   # 적지 않은 모든 나라
```

만든 사람이 따로 없는 워크스페이스(고객 기관 하나가 워크스페이스 하나인 제품)나, 그 사람들이 위의 `directory`에 없어 스스로 지불자가 될 수 없는 워크스페이스는 운영자가 결제 계정을 이어 준다.

```sh
admin payer set --workspace <제품의 payday tenant id> --billing-account <결제 계정 id> --yes loft
```

지금 기간에 아직 아무도 내지 않았으면 그 기간의 시작부터(워크스페이스가 그 안에서 생겼으면 생긴 때부터) 내고, 누가 냈으면 기간의 끝부터 낸다. 지난 기간에는 닿지 않는다.

지불자 없이 얼마나 지나면 제한하는지는 연체의 정책 표의 `payerless` 행이다(아래 "연체", 기본 30일, 읽기 전용은 60일).

결제 계정의 채널과 통화는 그 나라로, 결제 계정을 만들 때 `payers.channels`가 정한다. 국내 PG로 팔려면 `KR: {channel: PG_KR, currency: KRW}`다. 지도를 바꿔도 이미 있는 결제 계정은 그대로다. 옮기는 것은 기간 경계의 채널 전환이고, 아직 없다. 잘못 적은 지도(소문자 나라, 없는 채널, levyan이 받지 않는 통화)로는 뜨지 않는다.

지불자는 자기 결제 계정의 청구서와 정정 청구를 같은 방식으로 읽는다(`ListInvoices`, `GetInvoice`, `ListCreditNotes`). 대신 부르는 제품의 청구서만 보이고, 확정한 것만 보인다. 제품은 `Arrive`의 `label`로 워크스페이스의 이름을 알려 준다. 청구서의 줄이 그 이름으로 워크스페이스를 부른다. 줄마다의 내역(미터마다 사용량, 무료량, 사용량 크레딧, 금액)도 지불자로서 읽는다(`ListStatements`, `GetStatement`, #47). 그 결제 계정이 그 기간에 낸 워크스페이스의 내역이라서, 지불자가 바뀌기 전의 기간은 그때 내던 지불자에게만 보인다.

levyan이 roster에서 무엇을 부르는지는 [deploy/roster/app.yaml](deploy/roster/app.yaml)에 있다. levyan의 설정이 아니라 roster가 읽는 문서다(roster `docs/apps.md`, "Installing one"). roster 운영자는 이 파일을 roster가 있는 곳에 두고, 계정이 있는 tenant(위의 `directory`)에 levyan을 설치한다. `--dry-run`을 붙이면 쓸 것을 말하기만 한다.

```sh
roster --as admin app install --tenant loft --file app.yaml
```

키는 설치가 만들지 않는다. 둘 중 하나를 만든다. 배포 키(`rk_…`)는 `directory`와 함께 쓴다. 그 tenant가 levyan으로 답하는 호출이라 키에 메서드 목록이 없다.

```sh
roster --as admin control key add --narrowed levyan
```

디렉터리의 키(`rt_…`)는 설치가 만든 holder에 만들고, `directory`를 적지 않는다. 이 키는 자기 메서드 목록을 가지므로 문서의 `allow`를 모두 적는다.

```sh
roster --as admin key add --tenant loft --holder levyan --name levyan \
  --allow '/roster.HolderService/Get,/roster.SyncService/Watch,/roster.TenantService/Get,/roster.MeService/Get'
```

메서드가 모자라면 levyan은 뜨지만 지불자의 호출은 Unavailable이고, 로그가 roster가 거부한 메서드를 말한다. 설치를 다시 돌리면 모자란 키마다 무엇이 없는지와 새로 만드는 명령을 말한다. levyan의 다음 버전이 메서드를 더 부르면 `app.yaml`에 release가 하나 늘어난다. 새 파일로 같은 설치를 한 번 더 돌리면 role에 그 메서드가 더해진다. 배포 키는 그대로 쓰고, `rt_…`는 설치가 말하는 명령으로 새로 만들어 바꾼다.

`directory`는 tenant의 alias나 id다. levyan은 처음 부를 때 어느 tenant인지 한 번 읽고 그 뒤로는 id로 부른다. 그래서 roster에서 alias를 바꿔도 떠 있는 levyan은 그대로이고, 다음에 뜨기 전에 `directory`를 고친다. id로 적었거나 `rt_…`를 쓰면 고칠 것이 없다. roster가 꺼져 있어도 levyan은 뜬다. 그동안 지불자의 호출은 Unavailable이고, roster가 돌아오면 저절로 다시 답한다. `insecure`와 `ca_file`은 함께 쓰지 않는다.

levyan이 roster의 동기화 스트림을 잡은 연결은 30초마다 ping을 보내고 10초 기다린다(roster `docs/operating.md`, "A stream held open"). roster의 `server.keepalive.min_time`을 30초보다 길게 올린 배포에서는 roster가 그 연결을 끊는다. roster가 계정이 정지되거나 지워졌다고 하면 그 계정이 내던 워크스페이스는 기간 끝부터 지불자가 없다. 지워진 계정은 roster에 그 사람이 더 없을 때 결제 계정의 개인정보를 지운다. 사업자 정보 중 세금계산서에 필요한 것은 남긴다.

### 워크스페이스의 생애 사건

워크스페이스를 닫고, 되돌리고, 파기하면 제품이 그 시각과 함께 알린다(`Close`, `Restore`, `Destroy`). 닫혀 있는 동안은 청구하지 않고, 되돌리면 닫혀 있던 구간도 청구하며, 파기하면 그 시각에 끝난다. 닫힌 채 파기한 것은 닫힌 때부터 청구하지 않는다. levyan은 사건을 받은 순서가 아니라 시각의 순서로 읽으므로, 다시 보내도 늦게 보내도 된다. 닫힘이 든 기간을 이미 닫았다면 복원은 제때 와도 늦은 사건이고(`late`), 그 기간들이 다음 내역에서 정정된다. 무엇을 언제 보내는지는 [docs/apps.md](docs/apps.md) 5장이다.

```sh
curl -sX POST http://localhost:8080/levyan.v1.WorkspaceService/Close \
  -H 'Content-Type: application/json' -H 'Connect-Protocol-Version: 1' \
  -H "Authorization: Bearer $KEY" -d '{"workspace":"<워크스페이스의 tenant id>","dateOccurred":"2027-01-11T00:00:00Z"}'
```

### 청구서

`levyan serve`의 루프(`levyan.invoices.collect`, 기본 10분마다, `invoices.every`)가 닫힌 기간의 내역을 결제 계정마다 청구서로 모으고, 확정하고, 채널로 받는다. 채널마다 수금기가 있어야 한다. 수금기가 없는 채널의 청구서는 초안으로 모이기만 하고 확정하지 않는다. 판매자 채널의 세금은 `invoices.tax`(퍼센트, 기본 10)다. 운영자는 루프를 기다리지 않고 그 한 번을 지금 돌린다(`invoice collect`, 구현에서 정한 것). 루프와 같은 일을 그 운영자로서 하고(trail에 그 운영자가 남는다), 다 한 뒤에 답한다. 그래서 손으로 닫은 기간을 바로 청구서로 모을 수 있다.

```sh
admin invoice collect --yes              # 루프의 한 번을 지금: 닫힌 기간의 내역을 모으고, 초안을 정하고, 서류를 내고, 받을 것을 보낸다
admin invoice ls --state open loft
admin invoice show <invoice id>          # 줄, 정정 청구, 결제 시도, 그 결제 계정의 크레딧, 연체
admin invoice credit --amount 1000 --words '단가 착오' --yes <invoice id>    # 정정: 남은 금액에서 빼고, 나머지는 크레딧
admin invoice credit --reason refund --amount 1000 --yes <invoice id>        # 환불: 낸 만큼까지 채널로 돌려준다
admin invoice void --reason '계약 해지' --yes <invoice id>                   # 아무것도 내지 않은 미결 청구서만
admin invoice paid --amount 55000 --date 2027-02-05 --reference '홍길동' --yes <invoice id>  # 스스로 받지 않는 채널(이체)에서
admin price check loft                   # 내역의 채널과 통화에 가격이 없어 0원이 될 미터
```

가격이 없어서 0원이 된 내역 줄은 그 구간을 말하고(`unpriced`), 기간을 닫을 때 로그에 남는다. 어디에도 가격이 없는 미터는 팔지 않는 것이라 말하지 않는다.

MoR 채널의 수금이 시작하기 전(`invoices.mor.live_from`)에 끝난 기간의 초안은 그림자(`shadow`)로 닫히고 청구되지 않는다. 운영자는 `admin invoice ls --state shadow loft`로 보고, 지불자에게는 보이지 않는다. `invoice show`의 결제 시도에 "the channel holds more of its key"가 보이면, 채널이 그 키로 원장이 아는 것보다 많이 받은 것이다(두 번 받았거나, 실패한 시도의 키로 받았다). 대조가 그것을 찾고(`twice`), 운영자가 `admin reconcile refund`로 그 나머지를 돌려준다(아래 "대조와 경보").

**계좌이체.** 기관은 세금계산서를 받고 이체로 낸다(`bank_kr`). 결제 계정은 계약을 맺은 뒤 운영자가 연다. 청구서는 확정할 때 번호, 세금(10%), 기한(30일)을 받고, 세금계산서는 발행 대행으로 나간다. 어느 대행을 쓸지는 아직 정하지 않았고, 그래서 아직 이 채널을 설정할 수 없다(`invoices.bank_kr`, `docs/design.md` 15장).

```sh
admin price add --channel bank_kr --currency KRW --included 100 --unit-price 50 --effective 2027-01-01 --yes loft loft.assets.active
admin billing-account add --channel bank_kr --owner <roster 계정 id> --name 본부 \
  --registration <사업자등록번호 또는 고유번호> --business-name <상호> --tax-email <세금계산서 받을 곳> --yes
admin payer set --workspace <제품의 payday tenant id> --billing-account <위에서 연 결제 계정 id> --yes loft
admin invoice paid --amount 55000 --date 2027-02-05 --reference '<입금자명>' --yes <invoice id>
admin invoice credit --reason refund --amount 10000 --reference '<돌려보낸 이체>' --date 2027-02-10 --yes <invoice id>
```

### MoR (Paddle)

MoR 채널의 결제 계정은 Paddle의 구독으로 수금한다. 설정에 `mor` 블록이 있어야 한다. 없으면 MoR은 없는 것이다. 결제창(`StartCheckout`, `CompleteCheckout`)은 FailedPrecondition이고, 웹훅도 이벤트 끌어오기도 돌지 않는다. 그 밖에는 바뀌지 않는다.

```yaml
mor:
  kind: paddle
  environment: sandbox                                # 또는 live. 키도 API도 따로다
  api_key: "${file:/run/secrets/levyan-paddle/api_key}"            # pdl_sdbx_apikey_… / pdl_live_apikey_…
  webhook_secret: "${file:/run/secrets/levyan-paddle/webhook_secret}" # pdl_ntfset_…. 없으면 웹훅을 받지 않는다
  client_token: test_…                                # 페이지가 결제창을 여는 공개 토큰
  plans:                                              # 통화마다 0원 월 플랜(pri_…)
    KRW: pri_…
    USD: pri_…
  # tolerance: 5s                                     # 웹훅 서명 시각의 허용 오차
  # pull: 1m                                          # Paddle의 이벤트 목록을 읽는 주기
invoices:
  mor:
    live_from: "2026-12-01T00:00:00+09:00"            # MoR 채널의 수금이 시작하는 때. mor이 있으면 꼭 적는다
```

- **키.** API 키에는 transactions, subscriptions, adjustments의 읽기·쓰기와 notifications의 읽기(이벤트 목록, `notification.read`) 권한이 있어야 한다. 키와 웹훅 비밀은 파일로 마운트하고 `${file:…}`로 가리킨다. `levyan config`는 참조만 출력한다.
- **플랜.** `payers.channels`가 MoR로 파는 통화마다 플랜이 있어야 한다. 기본값이면 KRW와 USD다. 없으면 levyan은 뜨지 않는다.
- **웹훅.** 두 번째 리스너(`server.http.addr`)의 `POST /webhooks/mor/paddle`이다. Paddle의 알림 대상(notification destination)을 이 주소로 만들고 `transaction.*`, `subscription.*`, `adjustment.*` 이벤트를 고른다. 그 대상의 비밀이 `webhook_secret`이다. 이 리스너에도 `server.tls`가 걸린다(아래 "배포"). 서명이 맞지 않으면 400, levyan이 담지 못하면 503이고 Paddle이 다시 보낸다.
- **이벤트 끌어오기.** levyan은 Paddle의 이벤트 목록(`GET /events`)을 1분마다 읽어 같은 inbox에 담는다(같은 이벤트는 한 번). 그래서 웹훅이 닿지 않는 배포(인터넷에서 닿지 않는 스테이징)도 Paddle의 소식을 받는다. 웹훅 비밀을 적지 않으면 웹훅 없이 이것만 한다.
- **수금.** `levyan.invoices.collect`가 MoR 채널의 청구서를 확정하고, 지불자의 구독에 일회성 청구로 보낸다. 정정 청구의 환불은 그 청구가 든 거래에서 돌려준다. 라이브의 환불은 대부분 Paddle의 승인을 기다린다. 결과는 다음 순회의 조회로 정산하고, inbox가 받은 웹훅과 이벤트로도 바로 정산한다. 같은 결제를 두 번 정산하는 일은 없다.
- **수금 시작(`invoices.mor.live_from`).** 이때부터 끝나는 기간을 확정하고 청구한다. 그 전에 끝난 기간의 초안(그림자 청구)은 그림자로 닫고 청구하지 않는다. `mor`이 있는데 이것이 없으면 levyan은 뜨지 않는다. RFC 3339로 오프셋과 함께 적는다. 지금이나 그 뒤의 때로 둔다. 그 전으로 두면, 이미 모은 초안 가운데 그때 뒤의 몫도 그림자가 되어 청구되지 않는다(`docs/design.md` 17장 96번).
- **수금할 수 없는 결제 계정.** 구독이 없거나 해지되었거나, 연체, 일시정지, 고객 행동 필요이면 청구를 보내지 않는다. 그 시도는 실패하고, 코드가 그 상태를 말한다(`no_subscription`, `canceled`, `past_due`, `paused`, `needs_action`). 다음 시도는 연체의 정책 표가 정하고, 수금할 수 있게 되면 바로 청구한다(아래 "연체").
- **루프**: `levyan.mor.inbox`(inbox를 처리하고, 거래가 말하는 결제를 정산한다)와 `levyan.mor.events`(이벤트를 읽는다). 한 프로세스에서만 돈다.

### 연체: 재시도, 유예, 제한

청구가 실패한 청구서는 거절의 종류(`temporary` 일시적, `replace` 결제수단 교체 필요, `fraud` 부정 의심, `other` 그 밖)마다 정책 표의 행을 따른다. 시각은 모두 그 청구서의 첫 실패에서 잰다. 아래 기본값은 대표가 정했다(2026-11-01, `docs/design.md` 15장의 연체, 17장 3번). 모두 설정으로 바꿀 수 있다.

```yaml
dunning:
  every: 1m                    # 연체 루프(levyan.invoices.dunning)가 보는 주기
  kinds:
    temporary: {retries: [24h, 72h, 168h], grace: 336h, restrict: after_grace, readonly_after: 1440h}
    replace:   {retries: [], grace: 336h, restrict: after_grace, readonly_after: 1440h}
    fraud:     {retries: [], grace: 0s, restrict: at_once, readonly_after: 1440h}
    other:     {}              # 적지 않은 것은 temporary를 따른다
    payerless: {grace: 720h, restrict: after_grace, readonly_after: 1440h}   # 지불자 없는 워크스페이스. 재시도는 없다
```

- **재시도.** 행의 때가 오면 새 시도(새 키)로 같은 수금기에 보낸다. 루프가 두 번 돌아도, 여러 프로세스가 돌아도 한 때에 한 번이다. levyan이 멈춘 동안 지나간 때들은 마지막 하나만 한다.
- **다시 수금할 수 있게 되면 바로.** MoR 결제 계정의 수금 상태가 그 청구서의 마지막 청구 뒤에 `COLLECTABLE`이 되면(새 결제창, 승인한 결제, Paddle이 받은 밀린 결제) 일정과 상관없이 바로 청구한다.
- **제한.** 유예가 끝나면(`restrict: at_once`면 첫 실패부터) 그 청구서의 줄의 워크스페이스에 `<제품>.restricted` ON을 준다(규칙 `dunning`). 지불자 없는 워크스페이스의 제한(규칙 `payers.grace`)과 같은 키이고, 둘 다 제한하면 둘 다 풀릴 때까지 제한된다. 앱은 청구되는 것을 늘리는 일을 막고, 일상 업무는 계속된다.
- **읽기 전용.** 첫 실패에서 `readonly_after`(기본 60일)가 지나도 결제되지 않았으면 같은 워크스페이스에 `<제품>.readonly` ON을 준다(규칙 `dunning.readonly`). 제한의 두 번째 단계다. 앱은 읽기, 내보내기와 내려받기, 결제, 워크스페이스 닫기와 떠나기, 부르는 사람 자신의 것(자기 계정, 자기 알림) 말고는 모든 쓰기를 거부한다([docs/apps.md](docs/apps.md) 3장). 지불자 없는 워크스페이스는 지불자가 없어진 때부터 잰다(규칙 `payers.readonly`). `readonly_after`는 그 행의 제한보다 이를 수 없다. `restrict: at_once`가 아니면 `grace`보다 짧게 적은 표로는 뜨지 않는다.
- **회수 불가.** 남은 재시도가 없고 유예가 끝나면 청구서는 `uncollectible`이다. 받을 돈은 그대로이고 제한도 이어진다. 그 뒤에 청구가 성공하면 결제됨이 된다.
- **회복.** 결제되면(정정 청구나 무효로 받을 것이 없어져도) 연체 루프가 다음 번에(1분 안) 제한과 읽기 전용을 함께 끝낸다.
- 표를 잘못 적으면(때가 앞뒤로 뒤섞인 재시도, 0이나 음수, 모르는 종류, `payerless`의 재시도, 제한보다 이른 `readonly_after`) 뜨지 않고, 그 위치와 함께 말한다.
- 운영자는 `admin invoice show`의 `dunning` 줄에서 종류, 첫 실패, 다음 재시도, 유예의 끝, 제한되는 때, 읽기 전용이 되는 때를 본다. 지불자와 제품이 보는 것은 [docs/apps.md](docs/apps.md) 6장이다.

### 대조와 경보

`levyan serve`의 루프(`levyan.reconcile`, 기본 하루마다, `reconcile.every`)가 levyan이 가진 것을 채널이 답하는 것과, 그리고 levyan 자신과 맞춰 본다. 이벤트는 빠지고, 겹치고, 순서가 바뀐다고 전제하고(levyan#1의 정합성 원칙) 만든 길들이 대부분을 스스로 바로잡는다. 대조는 그 길들이 놓친 것을 찾는 뒷받침이다. 찾은 것은 종류와 대상마다 하나(finding)로 남고, 그대로이면 다시 쓰지 않고, 바뀌면 고치고, 더 찾지 못하면 해결된 것으로 둔다.

```yaml
reconcile:
  every: 24h          # 한 번 도는 주기
  window: 168h        # Paddle의 거래(마지막으로 바뀐 때로)와 조정(만든 때로, 그 거래와 함께)을 이만큼 거슬러 읽는다
  stale:
    unknown: 1h       # 요청됨·알 수 없음으로 머문 시도(마지막으로 보낸 때부터)
    pending: 72h      # 채널이 갖고 있는 시도(승인을 기다리는 환불 등)
    period: 24h       # 끝나고 유예(periods.grace)가 지났는데 닫히지 않은 기간
    draft: 24h        # 마지막 기간이 닫혔는데 정하지 않은 초안
    statement: 24h    # 어느 청구서에도 없는 내역(결제 계정이 있는 것)
    notice: 1h        # 처리하지 못한 Paddle의 notice
    mirror: 168h      # Paddle에 확인하지 않은 살아 있는 구독 사본(이 뒤로는 다시 묻는다)
```

```sh
admin reconcile run                      # 지금 한 번: 무엇을 찾았고, 무엇이 새로 생기고 바뀌고 해결되었는지
admin reconcile ls                       # 지금 그런 것(열림, 받아들임). --state resolved|all, --kind twice, --product loft
admin reconcile show <finding id>        # 무엇에 관한 것인지(행들), 그리고 바로잡는 명령
admin reconcile accept --reason '지불자와 합의함' --yes <finding id>   # 그대로 받아들인다. 말하는 것이 바뀌면 다시 열린다
admin reconcile refund --yes <attempt>   # 두 번 청구된 키의 나머지를 돌려준다(REFUND 시도, 원장을 거쳐)
admin reconcile settle --yes [--transaction txn_…] <attempt>   # 시도를 채널의 답으로 정산한다
admin reconcile rule --yes [--rule payers.grace] loft          # 제품의 규칙을 지금 다시 따른다
```

| 종류 | 심각도 | 바로잡는 것 |
| --- | --- | --- |
| `charge_unmatched` 원장은 성공이라는데 Paddle에 그 키·금액의 결제된 거래가 없다 | error | 살펴보고 받아들인다 |
| `key_unknown` levyan의 키를 가진 결제된 거래인데 그 키의 시도가 없다 | critical | 살펴보고(다른 배포?) Paddle에서 돌려주거나 받아들인다 |
| `twice` 키가 원장이 아는 것보다 많이 청구되었다 | critical | `reconcile refund`, 또는 받아들인다 |
| `attempt_stale` 요청됨·알 수 없음·진행 중으로 오래 머문 시도 | warning | `reconcile settle`. 루프가 다시 묻는다 |
| `refund_unmatched` 원장은 환불 성공이라는데 Paddle에 그 키·금액의 승인된 환불이 없다 | error | 살펴보고 받아들인다 |
| `adjustment_unknown` Paddle이 levyan의 청구에서 돌려주거나 되가져간 것(대시보드 환불, 차지백)인데 원장에 그 환불이 없다 | error | 살펴보고 받아들인다 |
| `invoice_paid_differs` 청구서의 받은 금액·크레딧이 시도·크레딧 행과 다르다 | error | 살펴보고 받아들인다 |
| `invoice_state_differs` 남은 것이 없는 미결·회수 불가, 남은 것이 있는 결제됨 | error | 살펴보고 받아들인다 |
| `credit_differs` 크레딧 잔액이 음수이거나 다른 통화, 또는 행이 그 출처와 다르다 | error | 살펴보고 받아들인다 |
| `refund_not_made` 정정 청구가 돌려준다는 것을 환불이 돌려주지 못했다 | error | 살펴보고(17장 70번) 받아들인다 |
| `statement_uninvoiced` 결제 계정이 있는 내역이 어느 청구서에도 없다(또는 둘 이상) | error | 살펴보고 받아들인다 |
| `lines_differ` 청구서의 줄이 그 내역과, 소계가 그 줄과 다르다 | error | 살펴보고 받아들인다 |
| `overcollected` 청구서가 청구 둘 이상으로, 또는 더 받을 것이 없는데 받았다(그 돈은 크레딧이 되어 있다) | error | 살펴보고 받아들인다 |
| `grant_missing` 규칙(`payers.grace`, `payers.readonly`, `plans`, `dunning`, `dunning.readonly`)이 원하는데 없는 Grant | error | `reconcile rule` |
| `grant_left` 아무것도 원하지 않는데 살아 있는 Grant(규칙이 원하지 않거나, 없어진 규칙이거나, 파기된 워크스페이스) | error | `reconcile rule` |
| `period_unclosed` 끝나고 유예가 지났는데 닫히지 않은 기간 | warning | `period close` |
| `draft_stale` 정해야 하는데 정하지 않은 초안(수금기가 없는 채널 등) | warning | 살펴보고 받아들인다 |
| `notice_stuck` 처리하지 못한 notice | warning | 없다. inbox가 다시 묻는다 |
| `mirror_stale` 오래 확인하지 않은 구독 사본, Paddle보다 뒤처진 사본 | warning | 없다. 루프가 다시 묻고 바로잡는다 |
| `readings_missing` 보유 시간(36시간)보다 오래 값을 보내지 않은 워크스페이스(제품·미터마다 하나) | warning | 살펴보고(제품의 리더) 받아들인다 |
| `check_failed` 검사를 하지 못했다(Paddle에 물을 수 없다 등) | error | 살펴본다. 다음 번에 다시 한다 |

- **돈은 움직이지 않는다.** 루프는 채널에 다시 묻는 것만 한다. 나가 있는 시도는 수금 루프가 묻는 그 길로(`Ask`), 오래 확인하지 않은 구독 사본은 inbox가 묻는 그 길로 다시 묻는다. 둘 다 몇 번을 해도 같다. 돈을 움직이거나 기록을 바꾸는 것은 운영자의 명령이고, trail에 그 운영자가 남는다.
- **경보.** 게이지 `levyan.reconcile.findings`(열린 것의 수, `levyan.finding.kind`와 `levyan.finding.severity`로, 모든 종류를 0까지 기록한다)와 `levyan.reconcile.ran`(마지막으로 끝난 때, 초)을 낸다. 열린 것마다 그 심각도의 로그 한 줄(warning은 WARN, error와 critical은 ERROR)도 남긴다. 받아들인 것은 열린 것으로 세지 않는다.
- **찾은 것은 운영자의 것이다.** 제품도 지불자도 볼 수 없다(global, policy 표에 없다, API에 없다). 지우지 않는다.
- MoR을 설정하지 않은 배포에서는 Paddle의 검사(거래, 구독 사본, notice)를 건너뛴다.

## 배포

이미지는 `ghcr.io/lesomnus/levyan:edge`이고, `main`에서만 올라간다. 두 바이너리가 다 들어 있다. 기본 엔트리포인트는 `levyan serve`이고, 운영자의 문은 `--entrypoint /usr/local/bin/levyan-admin`으로 띄운다.

운영 DB는 PostgreSQL이다.

```sh
LEVYAN_DB_DRIVER=pgx LEVYAN_DB_DSN='postgres://…' levyan migrate
```

여러 프로세스로 띄우면 `spin.lease: postgres`와 `watch.broker: postgres`를 쓴다. 이미지 안에는 설정 파일이 없다. 모든 것은 `LEVYAN_*` 환경 변수나 `--config`로 받는다. 비밀(운영자 키, trail의 키)은 파일로 마운트하고 `${file:…}`로 가리킨다. 로그에는 남지 않는다.

**TLS.** `server.tls`는 두 리스너, gRPC(`server.addr`)와 HTTP(`server.http.addr`)에 함께 걸린다.

```yaml
server:
  tls:
    cert: ${file:/run/secrets/levyan-tls/tls.crt}
    key: ${file:/run/secrets/levyan-tls/tls.key}
```

- 인증서를 적으면 두 포트 모두 TLS만 받는다. HTTP 포트도 `https://`로 부르고, 평문 요청은 400이다. 적지 않으면 둘 다 평문이다(앞에 TLS를 끝내는 프록시가 있을 때, 또는 개발할 때).
- 인증서를 읽지 못하면 levyan은 뜨지 않는다. 인증서를 바꾸면 다시 띄운다.
- `client_ca`를 적으면 두 포트 모두 클라이언트 인증서를 요구한다. Paddle은 웹훅에 그런 인증서를 내지 못한다. 웹훅을 받는 배포는 `client_cert_optional: true`를 함께 적거나, 웹훅을 끝내고 자기 인증서로 다시 부르는 프록시를 앞에 둔다.
- 운영자의 문(`levyan-admin serve`, `admin.addr`)에는 걸리지 않는다. 그 문은 평문이고, 기본 주소는 loopback이다.

## 개발

```sh
scripts/gen.sh                # 스키마(proto/)나 API(api/)를 고친 뒤: pd gen, 그리고 API
go tool pd gen --check .      # CI가 돌리는 것: 생성 결과가 스키마와 같은지
scripts/api.sh --check        # 그 다음에: API의 생성 코드가 .proto와 같은지
go tool pd doctor .

go test ./...                                             # SQLite
PDTEST_POSTGRES='postgres://…?sslmode=disable' go test ./... # PostgreSQL
```

출시 전에는 앞 빌드가 저장하고 내보내고 설정받은 것을 남기지 않는다(대표, 2026-11-09). 그것을 깨는 변경은 옮겨 주는 길 없이 호환 epoch(`.github/compat-epoch`)를 하나 올리고, 스테이징은 처음부터 다시 만든다. CI는 다른 epoch의 빌드를 짓지도 마이그레이션하지도 않고, 그렇다고 알린다(`CLAUDE.md`).

출시부터는 main에 이미 있는 엔티티에 필드를 더할 때 기본값을 주거나 NULL을 허용한다(Claude, 2026-10-31). 행이 있는 테이블에는 그런 열만 더할 수 있다. 출시 전에는 둘 다 없는 필드가 epoch를 올린다. 확인은 `scripts/upgrade.sh BEFORE NOW`가 한다(CI의 `upgrade`). 같은 epoch의 앞 빌드가 데이터를 쓰고, 이 빌드가 그 DB를 마이그레이션한 뒤 다시 읽는다. `BEFORE`와 `NOW`는 각 빌드의 `levyan`, `levyan-admin`이 든 디렉터리다(`go build -o <디렉터리>/ ./cmd/levyan ./cmd/levyan-admin`). PostgreSQL에서도 보려면 빈 DB를 `UPGRADE_POSTGRES`에 준다.

`pd gen`은 자기가 고정한 buf를 받아서 쓰고, `scripts/api.sh`도 `go tool pd buf`로 그 buf를 쓴다. API(`api/`)는 따로 된 모듈이라 `pd gen`이 건드리지 않는다(payday#189). `scripts/gen.sh`가 둘을 차례로 한다. 이 저장소에는 페이지(TS)가 없으므로 node는 필요 없다.

`CLAUDE.md`는 이 저장소에서 일하는 법을 영어로 적은 것이다.
