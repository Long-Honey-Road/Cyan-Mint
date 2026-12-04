# Один диспетчер для чата и MCP

Стенд `-dispatcher-demo` принимает запросы CLI через `ui.sock`. Сборка с тегом `loom_dispatcher` также принимает входящие MCP-запросы через `mcp.sock`. Оба сокета создаются в приватном каталоге стенда. Для MCP используется Streamable HTTP поверх Unix-сокета. Доступ к нему определяется правами владельца каталога. По TCP стенд входящие MCP-запросы не принимает.

```mermaid
flowchart LR
    A["Чат → агент Loom"] --> T["Loom tool.Runtime"]
    M["MCP-клиент → mcp.sock → MCP-сервер Loom"] --> T
    T --> D["Диспетчер Cyan-mint"]
    C["butler-cli → ui.sock"] --> D
    D --> P["Каталог и политика"]
    D --> J["Аудит"]
    D --> G["Локальный инструмент"]
    D --> R["Исходящий MCP"]
```

Cyan-mint подключает диспетчер как `tool.Runtime` к агенту и MCP-серверу Loom. Loom приводит запросы обоих протоколов к общему вызову и оформляет ответ для клиента. Каталог для обоих маршрутов строит диспетчер. В нём остаются инструменты с решением `allow` или `ask`. При вызове ядро заново вычисляет правило и пишет источник в журнал. Для чата это `loom_chat`, для MCP — `local_mcp`, для прямого CLI — `local_ipc`. На этой стадии все три маршрута используют одну политику стенда. Разрыв MCP-соединения отменяет ещё выполняющийся вызов. Если запрос уже ушёл во внешний сервис и ответ потерян, его исход может остаться неизвестным.

MCP и Loom видят одинаковые имена инструментов, например `local_stage_set_mode_…`. Диспетчер вычисляет такое имя из пары `source + name` при регистрации. Читаемая часть помогает ориентироваться, а суффикс отличает инструменты после замены символов или сокращения имени. Стабильная пара остаётся ключом для TOML и прямых вызовов CLI. Смена правила не меняет имя. Прямой вызов скрытого имени проходит через ту же проверку и получает отказ.

При обычном запуске MCP-сокет находится в подкаталоге `dispatcher` каталога
[конфигурации](dispatcher.md#обычный-запуск). После изменения политики
следующий запрос `tools/list` получает свежий каталог. Вызов по имени из
устаревшего каталога всё равно проверяется по действующей политике.

## Ручная проверка

Для проверки чата и входящего MCP нужны Cyan-mint и Loom с веток `feat/dispatcher`. Выполни команды из checkout Cyan-mint и подставь абсолютный путь к Loom. Если файл `go.work` уже существует, подключи в него нужный checkout командой `go work use` вместо `go work init`.

```sh
go work init . /путь/к/loom
go list -m -f '{{.Dir}}' github.com/Long-Honey-Road/Go-loom
demo=$(mktemp -d /tmp/cyan-mint-demo.XXXXXX)
cp docs/dispatcher-demo.toml "$demo/policy.toml"
go build -o "$demo/butler-cli" ./cmd/butler-cli
printf '%s\n' "$demo"
go build -tags loom_dispatcher -o "$demo/cyan-mint" ./cmd/cyan-mint
"$demo/cyan-mint" -dispatcher-demo "$demo"
```

Останови предыдущий экземпляр перед повторным запуском с тем же каталогом. Тег включает чат с инструментами и входящий MCP через общий `tool.Runtime` локального Loom. Сборка без тега поддерживает вызовы из CLI и подключение исходящих MCP-серверов. Чат с тегом использует тестовую модель с командой `call`. Ключ модели не нужен.

Во втором терминале задай `demo` путём к тому же каталогу. Функция ниже отправляет обычный MCP-запрос в локальный сокет. Для обработки ответов в примере используется `jq`.

```sh
mcp_rpc() {
  curl -fsS --unix-socket "$demo/mcp.sock" \
    -H 'Content-Type: application/json' \
    -H 'Accept: application/json, text/event-stream' \
    -H 'MCP-Protocol-Version: 2025-11-25' \
    --data "$1" http://localhost/mcp
}

catalog=$(mcp_rpc '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}')
printf '%s\n' "$catalog" | jq '.result.tools[] | {name,title}'
stage=$(printf '%s\n' "$catalog" | jq -r '.result.tools[] | select(.title == "local:stage / set_mode") | .name')

request=$(jq -nc --arg name "$stage" \
  '{jsonrpc:"2.0",id:2,method:"tools/call",params:{name:$name,arguments:{mode:"on"}}}')
mcp_rpc "$request" | jq '.result.structuredContent'

printf 'call %s {"mode":"off"}\n' "$stage" | "$demo/butler-cli" -socket "$demo/ui.sock"
"$demo/butler-cli" -socket "$demo/ui.sock" tools call local:stage status
jq -c '{caller: .caller.source, tool, status, call_id}' "$demo/audit.jsonl"
```

MCP меняет режим на `on`, чат возвращает его на `off`, а журнал показывает оба источника. Подставь имя из строки `local:prod / set_mode` и повтори оба вызова. Они вернут `approval_required`, режим останется прежним. `local:retired` отфильтрован политикой и отсутствует в списке. Подтверждение действий из HUD относится к следующему чекпоинту.

## Подключить исходящий MCP

Положи `mcp.toml` рядом с `policy.toml` в каталоге стенда. Ниже пример для уже запущенного тестового MCP-сервера с инструментом `set_mode`.

```toml
format_version = 1

[[connections]]
id = "test-service"
url = "http://127.0.0.1:6101/mcp"
```

Ядро регистрирует его инструменты с источником `mcp:test-service`. Права задаются в `policy.toml` по этому ключу и имени инструмента. Само обнаружение инструмента права на вызов не даёт.

```toml
[[exceptions]]
source = "mcp:test-service"
name = "set_mode"
decision = "allow"
```

После перезапуска стенда:

```sh
"$demo/butler-cli" -socket "$demo/ui.sock" tools call mcp:test-service set_mode '{"mode":"on"}'
```

Каталог MCP и чат получат тот же инструмент по общим правилам.

Проверка адресата использует URL из конфига, привязанный к ID в приватном файле `mcp-<id>.endpoint`. Одинаковый URL можно подключать повторно. При смене адреса задай новый ID и его права. HTTP разрешён для loopback IP, для других адресов используется HTTPS. Переадресации отклоняются. Интеграции с авторизацией внешних серверов пока нет.

Демон загружает каталог при подключении. Если сервер сообщает об изменении списка, подключение прекращает отправлять вызовы до перезапуска стенда. Когда вызов уже отправлен и ответ утерян, журнал отмечает `unknown`, автоматического повторного вызова нет.

Автоматический тест поднимает два HTTP MCP-сервера с одноимёнными инструментами и проверяет, что запрос доходит только до разрешённого адресата:

```sh
go test ./internal/toolmcp -run 'TestMCPCallsPassThroughDispatcher|TestConnectionIDRejectsChangedEndpoint|TestLostMCPResponseHasUnknownOutcome'
```
