# Agent Conversation Handoff

[![Release](https://img.shields.io/github/v/release/tsai41/agent-conversation-handoff)](https://github.com/tsai41/agent-conversation-handoff/releases/latest)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

`ach` 是 macOS 上的 Claude Code／Codex 多帳號工具。你有多個訂閱帳號時，每個終端機各用各的帳號，不必重新登入；其中一個額度用完時，換到另一個帳號或另一個工具接續目前的對話。同一個 provider 的帳號可以共用設定，也能查看各 Claude 帳號的用量。選單介面只有繁體中文，只支援 macOS（arm64 與 amd64）。

```bash
curl -fsSL https://raw.githubusercontent.com/tsai41/agent-conversation-handoff/main/install.sh | bash
```

接續對話是在目標帳號開新對話，不是跨帳號或跨工具 `resume`：來源 session 永遠只讀，完整對話快照（handoff artifact）保留在本機；若來源已有有效的交接摘要，新對話優先讀摘要和後續差異，否則讀完整快照。

輪替多個訂閱帳號是否符合各 provider 的服務條款，由使用者自行負責。

## 功能

- 支援任意數量的 Claude 與 Codex 帳號。
- 從一個 `ach` 選單直接啟動任一帳號，啟動前會先印出是哪個帳號（編號、alias、home）。
- 在目前專案內挑選要接續的對話，顯示對話建立時間、截斷的對話 ID 與第一句需求；知道對話 ID 的話也可以直接打進搜尋框。
- Claude ↔ Claude、Claude ↔ Codex、Codex ↔ Codex 都能接續對話，使用同一套流程。
- 接續對話前使用 provider 官方 CLI 驗證目標帳號登入狀態。
- 新增帳號時可選擇與既有帳號共用同一份設定檔，之後改一次就全部生效。
- 在選單裡查看各 Claude 帳號的 5 小時與 7 天用量，資料來自 status line 寫下的 snapshot 檔。
- alias 僅供選單辨識，不接觸 token、Keychain 或認證內容。

## 前置需求

- macOS（arm64 或 amd64）。不支援 Linux，`install.sh` 在非 macOS 上會直接拒絕。
- zsh。provider 一律透過 login zsh（`zsh -lic`）啟動，所以 `~/.zshrc` 裡替 `claude`、`codex` 設的 wrapper 或環境變數都會生效。只有 `CLAUDE_CONFIG_DIR` 與 `CODEX_HOME` 例外：ach 會在 `~/.zshrc` 跑完之後，依選定的帳號重新設定。`ach launch` 較嚴格，見「確保用的是指定帳號」。
- `fzf`
- `curl`（macOS 內建）；若已安裝並登入 `gh`，安裝腳本會改用 gh 下載 release（選用）
- Claude Code CLI（`claude`）或 Codex CLI（`codex`）至少一個

不需要 Go、不需要 python3：安裝的是預先編譯好的單一執行檔。

macOS 可用 Homebrew 安裝：

```bash
brew install fzf
```

## 安裝

不需要 clone 整個 repo，直接抓 `install.sh` 執行即可：

```bash
curl -fsSL https://raw.githubusercontent.com/tsai41/agent-conversation-handoff/main/install.sh | bash
```

會依本機 arch 從最新的 GitHub Release 下載對應的 `ach` 二進位到 `~/bin/ach`，並用 release 附的 `SHA256SUMS` 驗證。過程每個步驟印一行，並標出實際安裝的版本；失敗時會說明卡在哪一步，以及沒有安裝任何東西。若要改安裝路徑，或用別的名字安裝（`COMMAND=<name>`）：

```bash
curl -fsSL https://raw.githubusercontent.com/tsai41/agent-conversation-handoff/main/install.sh | COMMAND=myname BIN_DIR=~/bin bash
```

若目標路徑已有同名檔案，安裝時會先備份成 `ach.bak-<日期>-<時間>`。例外：目標若是 symlink，會直接被取代，不備份。

macOS 預設的 PATH 不含 `~/bin`。安裝完若執行 `ach` 顯示 command not found，把它加進 PATH 並重新開啟終端（`install.sh` 偵測到 PATH 缺少時也會印出這行）：

```bash
echo 'export PATH="$HOME/bin:$PATH"' >> ~/.zshrc
```

從原始碼建置見〈[開發](#開發)〉。

## 第一次執行

在任意專案目錄執行：

```bash
ach
```

第一次執行會偵測常見既有帳號目錄（`~/.claude`、`~/.claude-2`、`~/.codex` 這類）。每個候選都必須由你確認後才會加入 registry，匯入時可選填 alias。若中途取消，不會留下空白或只完成一半的 registry。

同一個 provider 匯入了兩個以上帳號時，會問一次要不要讓它們共用第一個帳號的設定（見〈[共用設定](#共用設定)〉），之後也可以到 `帳號設定` > `跨帳號同步` 再做。

若沒有偵測到任何既有帳號目錄，registry 會建成空的。進入主選單後，先到 `帳號設定` > `新增帳號` 建立第一個帳號。

匯入的完整行為見 [docs/account-settings.md](docs/account-settings.md#第一次執行的匯入)。

## 主選單

主選單只問要做什麼，選完功能才選帳號。選單項目前面都有數字，按對應數字鍵直接選（不用按 Enter）。提示列下方的灰字說明這一層能按什麼鍵：

```text
選擇功能：
  4/4 ──────
  主選單
  數字鍵直接選 · ESC 離開
1. 使用帳號對話
2. 接手對話
3. 帳號設定
4. 查看用量
```

選 `使用帳號對話` 並選定帳號後，直接列出該帳號在目前專案的最近對話，第一列固定是「＋ 新開對話」。選既有對話，或在搜尋框直接輸入對話 ID，會以 provider 官方的 resume 指令開啟同一個 session。

選單裡按 ESC 一次退一層，在主選單按 ESC 才會結束程式。

帳號標籤的顯示規則、對話清單、路徑列與失敗時的提醒，見 [docs/menu.md](docs/menu.md)。

## 接手對話

`接手對話` 讓另一個帳號接續既有的對話：

1. 選擇來源帳號。所有已登記帳號都會列出，因為接手只讀來源帳號的檔案，不需要它的 CLI。
2. 依時間、對話 ID 與第一句需求選擇來源對話。已知對話 ID 的做法見「直接輸入對話 ID」。
3. 選擇目標帳號。排除來源帳號本身，只列出 CLI 已安裝的。
4. 使用 `claude auth status` 或 `codex login status` 驗證目標登入狀態。驗證通過的結果每個帳號快取 5 分鐘；沒通過的不快取，下一次會重新驗證。
5. 驗證通過後才建立對話快照。
6. 使用目標帳號開啟新對話。若來源 Agent 已保存有效的交接摘要，ACH 會自動附上後續對話，只需查必要的完整快照；不需要手動指定文件。詳見 [交接摘要與增量接續](docs/checkpoint.md)。

若目標沒通過登入驗證，不會建立對話快照。選單會印一行「提醒」並回到選擇目標帳號，登入後再選一次，或改選其他帳號；`ach h` 則直接以錯誤結束。同一帳號不能同時作為來源與目標。

### 快捷模式

已經知道 Claude 對話 ID 時，可以跳過選單：

```bash
ach h bbbbbbbb
```

前提：

- 已經執行過一次 `ach`，registry 已存在，否則會回報 registry 不存在。
- 已登記至少一個 Codex 帳號，且它的 CLI 已安裝。快捷模式固定是 Claude → Codex：只搜尋已登記的 Claude 帳號，並由 Codex 帳號接續；只有多個 Codex 帳號可用時才會顯示目標選單，路徑列寫「快速接手」，按 ESC 直接結束。其他方向請用選單。

`quick-handoff` 是同一功能的完整別名。

### 直接輸入對話 ID

對話清單只列目前專案、且只留最新 5 筆，所以你知道對話 ID 的那個對話常常不在清單裡。第 2 步直接在搜尋框把對話 ID 打進去就能指定，不用先選任何一列。

- 輸入對話 ID 的任一片段（例如 `bbbbbbbb`）即可，至少 4 碼，不分大小寫；多筆符合會依時間新到舊再讓你選一次。
- 會在所有已登記帳號裡找，來源帳號以實際找到的位置為準，不受第 1 步選的來源限制；目標帳號在來源確定之後才選。
- 不限專案。對話若是在別的目錄開的，會先印出原本的目錄提醒你，對話快照仍建立在目前專案。
- 專案完全沒有對話紀錄時一樣走得到。

## 指定帳號開新對話

給腳本或其他自動化工具用的入口，不開選單，直接用指定帳號在指定目錄開一個全新對話：

```bash
ach launch --account-id claude-2 --cwd ~/work/project --prompt-file /tmp/task.txt --permission-mode plan
```

- `--account-id`：必填，用 `ach accounts list --registry <path>` 列出的帳號 ID。不會自動選帳號，找不到就停止。
- `--cwd`：對話的工作目錄，省略時用目前目錄。目錄不存在或不是目錄時停止，不會改用其他目錄；檢查通過後目錄才消失也一樣停止。
- `--registry`：帳號 registry 的路徑，省略時用預設位置。用 `accounts list` 查的若是別的 registry，這裡要帶同一個。
- `--name`：只給 Claude 帳號，這次對話的顯示名稱，原樣交給 `claude --name`，會出現在輸入框、`/resume` 清單和終端機標題。不能以 `-` 開頭，也不能含換行或其他控制字元。
- `--prompt` 或 `--prompt-file`：第一句指令，二擇一，也可以都不給。多行內容請用 `--prompt-file`，省去 shell 引號問題。上限 64 KiB，以檔案原始大小計算（含頭尾空白），超過就停止。檔案內容送出前會去掉頭尾空白，`--prompt` 則原樣送出；檔案是空的或只有空白、或內容含 NUL 字元時停止。`--prompt-file` 請給一般檔案：沒有寫入端的 FIFO 會讓讀取一直等下去。
- `--permission-mode`：只給 Claude 帳號，可用 `acceptEdits`、`auto`、`dontAsk`、`manual`、`plan`。
- `--sandbox`、`--ask-for-approval`：只給 Codex 帳號，分別可用 `read-only`、`workspace-write` 與 `on-request`、`never`。

`--name` 或權限參數用在不對應的 provider，或值不符合上面的限制，都會直接停止。關閉全部權限檢查的值（`bypassPermissions`、`danger-full-access`）不提供。沒給權限參數時 `ach` 不會補預設值，由該帳號自己的設定決定：例如省略 `--sandbox`，Codex 就用帳號 `config.toml` 的 `sandbox_mode`。

有給參數但值是空字串（腳本裡變數沒設定時常見，例如 `--prompt-file "$FILE"`）會當成呼叫錯誤停止，不會當作沒給。

`--prompt-file` 只是換一種方式給內容：檔案內容和 `--prompt` 一樣會成為 provider CLI 的命令列參數，同一台機器上的 `ps` 看得到。敏感內容不要放進 prompt，改成一句短指令加上檔案路徑（例如「讀 `/path/to/task.md` 後照做」），讓對話自己去讀檔。

啟動前會用 provider 官方 CLI 即時驗證登入狀態，未登入就停止，請先從選單的帳號設定登入。驗證超過 15 秒沒有結果也當成未登入；若確定已登入，重試一次即可。provider CLI 沒有安裝時同樣停止。這個入口不讀任何對話紀錄、不建立對話快照、不 `resume`，也不寫入 registry 或其他設定檔。

結束碼：`2` 是呼叫方式有誤（參數錯誤或值不合），`1` 是其他原因而沒有啟動。成功時 `ach` 會直接變成 provider CLI，結束碼由它決定。

### 確保用的是指定帳號

環境裡的 API key、token 或雲端 provider 開關，優先順序高於帳號目錄裡的登入，會讓對話跑在別的身分上。`ach launch` 只在這一次啟動把它們拿掉，登入驗證和對話都只看指定帳號自己的登入，不改任何全域設定：

- Claude：`ANTHROPIC_API_KEY`、`ANTHROPIC_AUTH_TOKEN`、`CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR`、`CLAUDE_CODE_OAUTH_TOKEN`、`CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR`、`CLAUDE_CODE_OAUTH_REFRESH_TOKEN`、`ANTHROPIC_PROFILE`、`ANTHROPIC_CONFIG_DIR`、`ANTHROPIC_FEDERATION_RULE_ID`、`ANTHROPIC_ORGANIZATION_ID`、`ANTHROPIC_BASE_URL`、`ANTHROPIC_CUSTOM_HEADERS`，以及 `CLAUDE_CODE_USE_BEDROCK`、`CLAUDE_CODE_USE_VERTEX`、`CLAUDE_CODE_USE_FOUNDRY`、`CLAUDE_CODE_USE_MANTLE`、`CLAUDE_CODE_USE_ANTHROPIC_AWS`、`CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD`。
- Codex：`CODEX_ACCESS_TOKEN`、`CODEX_API_KEY`、`OPENAI_API_KEY`、`OPENAI_FEDERATION_RULE_ID`、`OPENAI_IDENTITY_TOKEN_FILE`。

不論這些變數來自呼叫端的環境，還是 shell 啟動檔（`.zprofile`、`.zshrc`），都會被拿掉，並在 stderr 印出變數名稱（不印內容）。帳號目錄變數（`CLAUDE_CONFIG_DIR` 或 `CODEX_HOME`）在啟動檔跑完後重設；預設的 `~/.claude` 帳號則是清除 `CLAUDE_CONFIG_DIR`。

`ach launch` 對 shell 包裝的支援範圍：

| 情況 | 結果 |
| --- | --- |
| `claude`／`codex` 是 `PATH` 上的一般指令 | 啟動，環境就是上面整理過的那一份 |
| 啟動檔匯出別的帳號目錄或上述變數 | 啟動，值被改回或拿掉 |
| `claude`／`codex` 有 alias | 啟動，alias 不套用 |
| `claude`／`codex` 是 shell function，不論內容 | 停止，不啟動 |
| 啟動檔把帳號目錄變數或上述變數設成唯讀 | 停止，不啟動 |
| 啟動檔或 `chpwd` hook 改掉、清空、`unset` 或不再匯出 `HOME`，目標是 Claude 帳號 | 停止，不啟動 |
| `chpwd` hook 進入 `--cwd` 後又切到別的目錄，或改掉 `PWD` | 停止，不啟動 |
| `chpwd` hook 發生讓 zsh 中止的錯誤，例如在 hook 裡直接 `cd` 造成無限遞迴 | 停止，不啟動 |
| `HOME` 不是絕對路徑或目錄不存在，目標是 Claude 帳號 | 停止，不啟動 |
| `HOME` 或 `--cwd` 換成指向同一個目錄的另一種寫法（例如 symlink） | 啟動 |
| 啟動檔留下背景工作，且在終端機裡被停止 | 停止，結束碼仍不是 0 |
| `PATH` 上的 `claude`／`codex` 是自行改環境的包裝腳本 | 偵測不到，照腳本的設定啟動 |

shell function 一律停止，是因為 function 可以呼叫其他 function、用 `local -x` 蓋過唯讀變數，或透過 `env` 帶入變數，`ach` 沒辦法確認它最後用哪個帳號。要用 `ach launch`，請把該 provider 的 function 包裝移除或改名；選單和其他入口仍照原樣套用包裝。對話裡若需要被拿掉的變數，請在對話開始後自行設定。

`HOME` 的檢查涵蓋所有 Claude 帳號：預設帳號（`~/.claude`）的目錄由 `HOME` 決定，其他帳號存在 macOS 鑰匙圈的登入也要靠 `HOME` 才找得到。Codex 帳號只看 `CODEX_HOME`，啟動檔改 `HOME` 不會停止。`ach` 不會替你把 `HOME` 或目錄改回來，請修正啟動檔後再執行。

`ach launch` 不替任意自訂的 shell 環境做防護。以下情況已知會發生，`ach` 不處理：

- 啟動檔把 `builtin` 重新定義成 function 或 alias：啟動腳本的檢查全部失效。
- 啟動檔在 `PATH` 前面加目錄：登入驗證用的是呼叫端的 `PATH`，啟動用的是啟動檔跑完後的 `PATH`，兩者可能是不同的 `claude`／`codex`。
- 啟動檔或 `chpwd` hook 呼叫 `exit`：`ach launch` 以它給的結束碼結束（`exit 0` 就是 0），沒有啟動任何東西。
- `PATH` 上的包裝腳本自行改環境（同上表最後一列）。

以下也管不到，而且沒有測試涵蓋：

- 登入已在伺服器端過期：登入驗證以 `claude auth status` 的結果為準，它可能仍回報已登入。這時對話會開在指定帳號上，但畫面顯示登入過期，要重新登入才能用。
- 設定檔的 `env` 區塊：Claude Code 會把 `settings.json` 的 `env` 寫進自己的環境並蓋過 shell 傳入的值，所以帳號目錄的 `settings.json`、專案的 `.claude/settings.json` 與 `.claude/settings.local.json` 都能把上面拿掉的變數設回來（專案與 local 設定不能設 `CLAUDE_CONFIG_DIR`）。用「共用設定」把 `settings.json` 連到多個帳號時，這個 `env` 也一起共用。
- Codex 的 `config.toml`：`model_provider`、`model_providers.<id>.env_key`、`openai_base_url` 可以改掉使用的 provider、金鑰來源與端點；專案的 `.codex/config.toml` 只在信任該專案後載入，且其中的 `model_provider`、`openai_base_url` 會被忽略。
- 帳號目錄設定檔裡的 `apiKeyHelper`、不在帳號目錄內的 Anthropic profile 與 gateway 登入。
- 啟動檔設定的 `DEBUG` trap、用 `hash` 改掉的指令路徑。
- 尚未確認是否影響身分、因此沒有拿掉的變數：`ANTHROPIC_UNIX_SOCKET`、`CLAUDE_CODE_USE_GATEWAY`、`CLAUDE_CODE_HOST_CREDS_FILE`、`CLAUDE_SECURESTORAGE_CONFIG_DIR`、`OPENAI_BASE_URL`。

第一次使用請在對話裡用 `/status` 確認帳號。

## 對話快照

對話快照（handoff artifact）是來源對話的唯讀完整副本，建立在目前專案內：

```text
.agent-handoffs/<UTC 時間>-<來源 SHA-256 前綴>/
├── manifest.json
├── source.jsonl
└── transcript.md
```

- `source.jsonl`：來源 session 的逐位元快照，保留未知事件與 `bridge-session`。
- `transcript.md`：供目標 agent 閱讀的 user／assistant 文字對話。
- `manifest.json`：來源類型、大小、SHA-256、建立時間與對話快照校驗值。

`.agent-handoffs` 權限為 `0700`，內容檔案為 `0600`，並由目錄內的 `.gitignore` 排除，不會出現在專案的 `git status`。

## 帳號設定

`帳號設定` 分成四項：

- 新增帳號：先選 provider，再選「使用既有目錄」（`~/.claude-3` 這類已存在、還沒登記的帳號目錄）或「建立新目錄」。建立新目錄會啟動 provider CLI 登入；使用既有目錄只登記，不啟動 CLI。兩種都會問要不要與第一個同 provider 帳號共用設定。
- 管理帳號：先選帳號，再選動作：登入／重新登入、修改 alias、封存或解除封存、從 ach 移除。「從 ach 移除」只取消 registry 登記，絕不刪除帳號目錄、session 或認證資料。
- 跨帳號同步：「讓所有帳號共用設定」與「同步專案信任到其他帳號」，見〈共用設定〉。
- 用量資料目錄：見 [docs/usage-snapshot.md](docs/usage-snapshot.md)，設定後存在 registry 裡，不用每次都帶 `--usage-dir`。留空即清除設定，改用預設路徑。

新目錄的命名、帳號編號與每個動作的完整行為，見 [docs/account-settings.md](docs/account-settings.md)。

### 封存帳號

不再常用、但想留著對話紀錄的帳號可以封存：它在所有清單裡排到最後，標籤加上「（已封存）」。封存只改 `accounts.json` 裡的一個欄位，帳號目錄、認證與對話紀錄都不動。封存後照樣能選、能繼續對話，也能當接手的目標。

到 `帳號設定` > `管理帳號`，選帳號後選「封存」；要還原就對同一個帳號選「解除封存」。命令列用法見 [docs/account-settings.md](docs/account-settings.md#封存帳號)。

### 共用設定

同一個 provider 的帳號可以共用設定與能力：`ach` 讓每個帳號的 `settings.json`、`skills/` 等項目成為指向第一個同 provider 帳號的 symlink，改一次全部生效。「第一個」指的是編號最小的帳號；封存不影響這個判斷，封存了編號最小的帳號，其他帳號仍然連到它。身分（token、Keychain）與對話（session、專案記錄）永遠各帳號獨立。

`同步專案信任到其他帳號` 則是另一件事：`.claude.json` 混著身分，不能用 symlink，只能把專案信任相關的白名單欄位一次性合併過去；跑之前請先關閉目標帳號的 Claude Code session。

哪些項目共用、既有檔案怎麼處理、備份與鎖的細節，見 [docs/shared-settings.md](docs/shared-settings.md)。

## 查看用量

`查看用量` 列出每個已登記帳號的 Claude 用量（5 小時與 7 天）。資料來自寫在磁碟上的 snapshot 檔，所以要先有寫入端，最簡單的是 `ach usage record`：在 Claude Code 的 [status line](https://code.claude.com/docs/en/statusline) 腳本裡，把 stdin 餵一份給它。

```bash
input=$(cat); printf '%s' "$input" | ~/bin/ach usage record
```

- 每個 Claude 帳號的 status line 都要有這一行。status line 設定在 `settings.json` 裡，帳號之間共用 `settings.json` 時（見〈共用設定〉）只要加一次。
- status line 是由 Claude Code 啟動的子行程，它的 PATH 不一定含 `~/bin`，所以這裡寫絕對路徑。若你用 `COMMAND` 或 `BIN_DIR` 改過安裝位置，請換成實際路徑。
- Codex 帳號也會列出，但不提供用量。

`使用帳號對話` 與 `接手對話` 選帳號時，同一份用量也會列在每個帳號旁邊，見 [docs/menu.md](docs/menu.md) 的〈帳號旁的用量〉。

`rate_limits` 只有 Claude Pro／Max 訂閱帳號才有。表格各欄的顯示方式、目錄、檔案格式、多份 snapshot 的選擇規則見 [docs/usage-snapshot.md](docs/usage-snapshot.md)。

## 設定檔位置

帳號 registry 預設在 `~/.config/agent-conversation-handoff/accounts.json`，用量 snapshot 預設在同目錄的 `usage/`。設環境變數 `ACH_CONFIG_DIR` 可整個改放別處；`ach menu`（與直接執行 `ach` 相同）、`ach h`、`ach launch`、`ach usage record` 與 `ach uninstall` 也接受 `--registry <路徑>`，`ach menu` 與 `ach usage record` 另有 `--usage-dir <目錄>`，優先於環境變數。

registry 寫入使用跨行程鎖與原子寫入，同時開多個 `ach` 不會互相覆蓋帳號異動。讀取時若 JSON 或結構損壞，工具會保留原檔、建立 `accounts.json.corrupt-<時間>` 備份並停止，不會自行覆寫重建。

## 安全邊界

- 不執行跨帳號或跨工具 `resume`。
- 不重用來源 session UUID。
- 不刪除 `bridge-session`。
- 不寫入或覆寫 provider 的 session 目錄。
- 不讀取或搬移 token、Keychain 與認證內容。
- 來源的 SHA-256 在對話快照發布前會再次驗證。
- 對話快照先在私有暫存目錄完成，成功後才原子發布。
- 建立失敗只清除暫存資料，來源 session 與既有對話快照都保留。

## 隱私

`source.jsonl` 與 `transcript.md` 是整段對話的完整副本，裡面可能有貼過的密鑰或敏感內容。它們會一直留在該專案的 `.agent-handoffs/`，直到你手動刪除。目錄內的 `.gitignore` 只擋 git，擋不住雲端同步工具，也擋不住 Docker build context。讓另一個組織的帳號接續對話，就是把這段對話的內容分享給該組織。

## 解除安裝

先預覽，不會改動任何檔案：

```bash
ach uninstall
```

確認清單無誤後，先關掉其他正在跑的 ach，再執行：

```bash
ach uninstall --yes
```

會刪除：

- 共用連結：換成實體複本。
- 設定目錄（預設 `~/.config/agent-conversation-handoff/`，或 `ACH_CONFIG_DIR` 指定的目錄）裡 ach 自己的檔案：`accounts.json`、`accounts.json.lock`、`accounts.json.corrupt-*`、`auth-cache.json`，以及預設位置的 `usage/`。目錄清空後才刪掉目錄本身。
- 執行檔：以你呼叫它的路徑為準，連同同目錄的 `<指令名>.bak-<時間>`。後者是 `install.sh` 覆蓋安裝時留下的舊版執行檔。

不會動：帳號目錄本身、認證資料、session、各專案的 `.agent-handoffs/`，以及你的 status line。共用前的原始設定備份（`<名稱>.bak-<時間>`、`.claude.json.bak-*`）與設定目錄裡 ach 以外的東西只印在結尾的「仍需手動處理」，不刪除。

解除安裝後要自己處理：

- 刪除對話快照：`ach uninstall` 結束時會印出 `find` 指令，用來找出各專案底下的 `.agent-handoffs/`。
- 把 `ach usage record` 從 Claude Code 的 status line 腳本拿掉（沒設定過就跳過）。

單項失敗會回報並繼續處理其餘項目。修正問題後重跑同一個指令，已完成的項目會略過。

拒絕執行的條件、處理順序、每一類檔案的處置、registry 何時保留，以及沒有可用的 `ach` 時的手動做法，見 [docs/uninstall.md](docs/uninstall.md)。

## 開發

- Go 1.26.5 以上（見 `go.mod`）。
- `make build`：建置 `dist/ach-darwin-arm64` 與 `dist/ach-darwin-amd64`。只要本機這一種 arch，也可以 `go build -o ~/bin/ach ./cmd/ach`。
- `make install` 不會建置，它跟 `install.sh` 一樣是下載最新 release。
- `go test ./...`：跑全部測試（`make test` 是同一件事）。

`skills/` 是維護者給 coding agent 用的開發、發版與安裝流程，使用工具不需要讀。

## 安全性回報

發現安全問題請用 GitHub 的 [Security Advisories](https://github.com/tsai41/agent-conversation-handoff/security/advisories/new)（private vulnerability reporting）私下回報，不要開公開 issue。

## 授權

MIT，見 [LICENSE](LICENSE)。
