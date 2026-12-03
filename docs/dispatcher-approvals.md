# Подтверждение вызовов диспетчера

На стенде флаг `-dispatcher-approvals` включает ожидание для инструментов с правилом `ask`.
В демонстрационном TOML это `local:prod / set_mode`. Прямой вызов, чат Loom и локальный MCP
попадают в одну очередь подтверждений. Операция ждёт решения до двух минут.

```mermaid
sequenceDiagram
    participant A as Чат A
    participant D as Диспетчер
    participant H as HUD
    participant B as Чат B
    A->>D: Tool call с политикой ask
    D->>D: Записать awaiting_approval
    Note over A: Бюджет на паузе, слот и модель освобождены
    D-->>H: Снимок ожидающих подтверждений
    B->>B: Обычный ход
    H->>D: Разрешить один раз по call_id
    D->>D: Повторить проверку и записать started
    D-->>A: Результат той же операции
```

Диспетчер валидирует аргументы до публикации запроса. Для подтверждённого вызова он повторно
проверяет право и отмену, затем пишет `started` до отправки. Локальное подтверждение
адресовано одному `call_id`. Повторное решение получает `approval_not_pending`.
Отказ и истечение срока дают `approval_denied` и `approval_expired`. Аргументы хранятся
в памяти и видны через приватный IPC как строка с исходным JSON. В журнале сохраняются
идентификатор, адресат и статус вызова. Учётные данные подключения в карточку не передаются.

Если процесс завершился с ожидающим запросом, при следующем открытии журнала он получает
`interrupted` с кодом `approval_interrupted`. Ожидание действует только в текущем процессе. Решение пользователя сохраняется в журнале до ответа интерфейсу. `approval_granted` означает, что подтверждение получено и обработчик ещё не запущен.
Для отправленной операции без итога действует прежний статус `unknown`.

## Ручная проверка

Собери Cyan-mint с локальным Loom из ветки `feat/dispatcher` через `go.work`. Временный
каталог и отдельный сокет позволяют проверять стенд независимо от основного демона.

```sh
demo=$(mktemp -d /tmp/cyan-mint-approval.XXXXXX)
cp docs/dispatcher-demo.toml "$demo/policy.toml"
go build -tags loom_dispatcher -o "$demo/cyan-mint" ./cmd/cyan-mint
go build -o "$demo/butler-cli" ./cmd/butler-cli
printf '%s\n' "$demo"
"$demo/cyan-mint" -dispatcher-demo "$demo" -dispatcher-approvals -dispatcher-turn-timeout 2s
```

В терминале HUD из ветки `feat/dispatcher` задай `demo` путём из вывода и запусти клиент:

```sh
CYAN_MINT_SOCKET="$demo/ui.sock" swift run CyanMintHUD
```

1. В чате A отправь `call local_prod_set_mode_8b6543acfdfb0eda {"mode":"on"}`. Должна появиться
   карточка с источником, методом, аргументами и кнопками `Allow once` и `Decline`.
2. Переключись в другой чат или открой новый через `+`. Отправь `ping` и дождись `pong`.
3. Подожди дольше двух секунд и нажми `Allow once`. После возврата в A видно итог исходного хода.
4. Повтори команду с режимом `off` и нажми `Decline`. Команда получит `approval_denied`.
   Условный сервис останется в режиме `on`.

Вместо кнопок можно смотреть и разрешать заявки из другого терминала. Для прямого `tool_invoke`, который ждёт ответа, используй отдельное соединение для управления подтверждением:

```sh
"$demo/butler-cli" -socket "$demo/ui.sock" tools approvals
"$demo/butler-cli" -socket "$demo/ui.sock" tools allow CALL_ID
"$demo/butler-cli" -socket "$demo/ui.sock" tools deny CALL_ID
"$demo/butler-cli" -socket "$demo/ui.sock" tools call local:prod status
```

Ветка содержит реализацию на стенде. Сборка без тега `loom_dispatcher` поддерживает очередь
подтверждений для прямого CLI. Чат с инструментами и входящий MCP на стенде включаются тегом.

## IPC

`chat_list` сообщает `approvals_enabled: true`, если ожидание включено. После этого HUD
шлёт `approvals_list` и получает `approvals_snapshot`. По тому же соединению приходят
новые снимки при изменениях. После переподключения клиент заново запрашивает список.

`approval_allow` и `approval_deny` принимают `call_id`. `approval_resolved` подтверждает
принятие решения. Итог инструмента приходит в исходный вызов. Управленческие команды
доступны через приватный IPC, MCP-каталог содержит пользовательские инструменты.
