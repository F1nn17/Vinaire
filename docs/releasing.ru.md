# Выпуск версий

[English](./releasing.md)

Релиз — это один номер версии, который стоит в трёх местах и должен совпадать: `version` и `appVersion` в chart'е
(`charts/vinaire/Chart.yaml`), раздел `## [x.y.z]` в `CHANGELOG.md` и git-тег `vx.y.z`. Workflow **Release**
(`.github/workflows/release.yml`) проверяет, что они совпадают, собирает образ, публикует его и chart в реестре
GitHub, подписывает оба через cosign (без ключей), прикладывает SBOM и подтверждение происхождения и создаёт тег и
GitHub Release — всё за один запуск: ничего не забыть и не нужно пушить тег руками.

## Как сделать релиз

1. **Подготовка** — в отдельной ветке запустите скрипт с новой версией:

   ```bash
   git switch -c release/v1.0.1
   scripts/release-prepare.sh 1.0.1
   git commit -am "release: v1.0.1"
   git push -u origin release/v1.0.1
   ```

   Он ставит `version` и `appVersion` в chart'е и превращает `## [Unreleased]` в changelog'е в
   `## [1.0.1] - <сегодня>` (над ним остаётся новый пустой `[Unreleased]`). Пустой `[Unreleased]` он не принимает —
   выпускать нечего.
2. **Проверьте и смержите** pull request. Проверки (CI, Security) должны пройти; `main` защищена.
3. **Полная проверка коммита слияния** — Actions → **CI** → *Run workflow*, ветка `main`, `sha` = полный 40-символьный id
   коммита на вершине `main` (`git rev-parse origin/main`); либо
   `gh workflow run ci.yml --ref main -f sha=$(git rev-parse origin/main)`. Запускается то, что push в `main` пропускает: интеграционные
   и e2e-тесты на k3d, браузерный тест Keycloak, обновление Helm с прежних релизов и оба HA-учения; в конце — один job
   **Full verification passed**, который успешен, только если успешны все они. Занимает около получаса.
4. **Выпуск** — Actions → **Release** → *Run workflow*, ветка `main`, версия `1.0.1`; либо
   `gh workflow run release.yml --ref main -f version=1.0.1`. Между шагами 3 и 4 ничего больше не вливайте в `main`: подтверждение
   относится к одному коммиту, а выпускается вершина `main`.

Workflow не запустится с другой ветки, для версии, которая не равна версии chart'а, для версии без раздела в
changelog'е и для уже существующего тега (выпущенную версию не заменяют). Описание релиза — раздел changelog'а;
версия с суффиксом (`1.1.0-rc.1`) публикуется как предварительная.

**Ворота.** Перед сборкой первый job (`gate`) проверяет, что выпускаемый коммит достижим из `main` и что workflow
**Security** и **CI** завершились `success` именно для этого коммита (их запуски на push в `main`; job'ы, которые идут только на
pull request, были зелёными в смёрженном PR). Запуск, который ещё идёт, ждут до 30 минут; отсутствие запуска, провал или
таймаут останавливают релиз до публикации (отказ по умолчанию). Поэтому после слияния pull request'а с релизом
**дождитесь, пока Security и CI на `main` закончатся** (можно сразу запустить релиз — он подождёт, но красная проверка его
провалит, и нужно починить `main` и запустить заново). Параметра «пропустить ворота» нет; срочный релиз — это сначала
исправление в `main`. Тег, отправленный руками, проверяется по тем же правилам.

**Полная проверка (вторая половина ворот).** Запуски на push мало говорят о самом коммите слияния: дорогие job'ы CI идут только
на pull request. Поэтому по умолчанию ворота требуют ещё и **ручной запуск `ci.yml` именно для этого коммита** (шаг 3):
`.github/scripts/verify-gate.sh` находит его через API по workflow и `head_sha`, берёт самый новый такой запуск и требует, чтобы
и запуск, и его job **Full verification passed** были `completed`/`success`. Идущий запуск ждут (до 30 минут); нет запуска для этого коммита
(запуск для другого коммита не считается), запуск провалился, отменён или пропущен, итогового job'а нет или он пропущен, либо
таймаут — релиз падает с сообщением о причине: сначала запустите проверку для этого коммита. Сам запуск не принимает `sha`, который
не равен вершине ветки, с которой он запущен, или недостижим из `main` (job `guard`) — поэтому его запускают на `main`, а не с боковой ветки.

**`fullVerification=false`** (галочка в Release, `-f fullVerification=false` в CLI) пропускает только эту вторую половину. Это явное
исключение с записью: ворота печатают `::warning::`, это видно в сводке запуска, а в описании GitHub Release появляется строка
*Published without full verification*. Остальное (коммит в `main`, зелёные Security и CI, Trivy, подпись) действует. У тега,
отправленного руками, такого параметра нет — для него полная проверка обязательна всегда.

**Что job выпуска делает с образом.** Образ собирается **один раз** в локальный Docker и сканируется Trivy (исправимые
HIGH/CRITICAL проваливают релиз) **до** публикации; `docker push` отправляет тот же образ, а его дайджест читается из ответа реестра
**один раз** и используется для подписи, SBOM CycloneDX, подтверждений и описания релиза. Затем шаг выполняет `cosign verify` и
`cosign verify-attestation --type cyclonedx` по этому дайджесту (и `cosign verify` для chart'а), причём личность подписанта задана **точно**:
этот файл workflow на той ссылке, с которой он идёт
(`https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/heads/main`), и OIDC-издатель GitHub. Если подпись или
подтверждение не проверяются, релиз падает до создания GitHub Release и тега. (Образ, загруженный в локальный Docker, не может нести
собственные SBOM/provenance BuildKit; подписанный SBOM и подтверждение происхождения GitHub покрывают опубликованный дайджест.)

Почему один workflow, а не «поставили тег — тег запустил релиз»: тег, созданный стандартным `GITHUB_TOKEN`, **не
запускает** другие workflow. Если тег создаёт сам workflow выпуска, не нужен ни отдельный токен, ни GitHub App.
Тег `v*`, отправленный руками, тоже работает и делает то же самое.

## Что охраняет версию

- **Значения чарта по умолчанию и `--reuse-values`.** При обновлении с `--reuse-values` Helm подменяет значения чарта по
  умолчанию значениями прежнего релиза, поэтому каждый шаблон сначала дополняет *отсутствующие* ключи (`vinaire.defaults`, из
  `charts/vinaire/files/defaults.yaml`). Этот файл — точная копия `values.yaml`: **меняя `values.yaml`, копируйте его**
  (`cp charts/vinaire/values.yaml charts/vinaire/files/defaults.yaml`); тест падает, если они различаются. Job `chart-upgrade` в
  CI ставит самый старый и последний прежний релизы и обновляет каждый с `--reuse-values`.
- **Инструменты, которые ставит CI** (k3d, Helm, govulncheck, gosec) закреплены в `.github/tool-versions.env`, k3d и Helm — с
  sha256 бинарника; чтобы обновить, поменяйте версию (и хэш) там — см. заголовок файла.

## Свидетельства CI в релизе

Гейт, **до сборки чего-либо**, собирает итоги обязательных jobs выпускаемого коммита (CI и Security по push в `main`, полный
прогон, CodeQL, если он был), измеренное там покрытие и id коммита
([`ci-evidence.sh`](../.github/scripts/ci-evidence.sh)); неуспешный обязательный job, отсутствующий прогон или покрытие
останавливают релиз. Публикующий job подписывает архив той же keyless-личностью, проверяет подпись и прикладывает архив к
GitHub Release. Покрытие — это артефакт `coverage` прогона CI, он хранится 90 дней: чтобы выпустить более старый коммит, запустите
для него CI заново.

```bash
cosign verify-blob vinaire-<version>-ci-evidence.tar.gz \
  --bundle vinaire-<version>-ci-evidence.tar.gz.sigstore.json \
  --certificate-identity https://github.com/F1nn17/Vinaire/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Покрытие, мутационные тесты и еженедельный отчёт

- **Покрытие** (job `coverage` в CI): операторы Go и строки `frontend/src/lib` не должны опускаться больше чем на 0,5 пункта ниже
  `.github/coverage-baseline.json`. Когда число выросло, поднимите базу (`node frontend/scripts/coverage.mjs go|frontend <отчёт>
  --update`) значением, которое напечатал **CI**: на другой машине числа немного другие.
- **Мутационные тесты** (`mutation.yml`, раз в неделю) для `authn`, `oidcbroker`, `stream` и `provision`; минимальная доля убитых
  мутантов каждого пакета — в `.github/mutation-thresholds.env` (первый измеренный прогон минус 2). В гейт релиза не входит.
- **[ci-status.md](./ci-status.md)** раз в неделю переписывает `ci-status.yml` и открывает pull request. Для этого нужна настройка
  *Allow GitHub Actions to create and approve pull requests* (Settings → Actions → General).

## Проверка выпуска

```bash
scripts/verify-release.sh 1.0.1             # подписи образа и chart'а, SBOM, chart рендерится
scripts/verify-release.sh 1.0.1 --install   # ... и ставит его во временный namespace
```

## Первый релиз (1.0.0) — чек-лист открытия репозитория

Уже сделано в репозитории: версия `1.0.0` везде, в changelog'е есть раздел `[1.0.0]`, workflow выпуска, скрипт
проверки, `SECURITY.md` и `CONTRIBUTING.md`, README, проверка всей истории на секреты (gitleaks: находок нет) и
путь Go-модуля, совпадающий с репозиторием (`github.com/f1nn17/vinaire`).

На GitHub, по порядку:

1. **Защитить `main`** — Settings → Rules → Rulesets → новый ruleset для ветки `main`: обязательный pull request,
   обязательные проверки (jobs *CI* и *Security*), запрет force-push и удаления.
2. **Разрешить workflow писать пакеты** — Settings → Actions → General → Workflow permissions: *Read and write*
   (сам job выпуска тоже запрашивает `packages: write`).
3. **Сделать репозиторий публичным** — Settings → General → Danger zone → *Change visibility*. Включите *Private
   vulnerability reporting* (Settings → Code security) — на него ссылается `SECURITY.md`.
4. **Выпустить** — запустить workflow, как выше, с версией `1.0.0`. (Первый запуск создаст тег `v1.0.0`.)
5. **Сделать пакеты публичными** — пакеты в ghcr.io сначала приватные: ваш профиль → Packages → `vinaire` и
   `charts/vinaire` → Package settings → *Change visibility* → Public. Пока этого нет, никто другой их не скачает.
6. **Проверить с чистой машины** — `scripts/verify-release.sh 1.0.0 --install` (или быстрый старт из README на
   одноразовом кластере).
7. По желанию: описание репозитория и темы (`kubernetes`, `k3s`, `dashboard`, `helm`), закрепить релиз.
