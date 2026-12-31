# 交接摘要與增量接續

交接摘要（checkpoint）讓來源 Agent 在額度或 context 緊張前保存接手所需的工作狀態。使用者照常從 ACH 選擇來源及目標帳號；有效摘要會被自動採用。ACH 不會自行呼叫模型、不會更換來源帳號或中斷來源 session，而是接受來源 Agent 保存的摘要。

- 先取得 anchor，再由來源會期撰寫摘要並保存。Anchor 記錄完整 JSONL 行邊界的長度及 SHA-256。
- 保存與接手時再次檢查相同來源的前綴；若已追加對話，沿用摘要並附加差異。截斷、重寫、不同來源、超過安全閱讀界線或無有效摘要時，沿用原本完整對話快照，不隱藏後續事件。
- 完整 source.jsonl、transcript.md 和 manifest.json 仍保留；有效 checkpoint 額外附 checkpoint.md、delta.md、delta.jsonl（未渲染工具事件亦保留）。目標先讀摘要與差異，有必要才定位完整記錄；摘要不是驗證結果或新的授權。
- 摘要與 checkpoint 索引在帳號 registry 同層的 checkpoints/，目錄 0700、文件 0600。這是使用者資料，解除安裝不自動刪除。不存在的資料不影響正常接手。

## 來源 Agent 整合接口

在來源會期使用已知的本機 transcript 路徑，先捕捉 anchor（stdout 為 JSON），再保存摘要：

    ach checkpoint anchor --session /path/to/session.jsonl --source-type claude --session-id UUID > anchor.json
    ach checkpoint save --anchor anchor.json --summary continuation.md

anchor.json 和 continuation.md 請先存在來源 Agent 可寫入的私有暫存目錄。摘要需包含當前目標、使用者定案及授權、worktree/branch/HEAD、已驗證與未驗證事項、進行中的資源責任及下一步，避免憑證和不必要個資。save 可以帶 --registry 選用相同 registry；後續正常 handoff/menu/quick-handoff 會讀該 registry 的 checkpoint，不需要另一個選單選項。

ACH 不保證摘要語意正確；接手 Agent 要查看實際 repo／資源狀態和需要的原始證據。使用 status-line 資料觸發保存的策略是呼叫端責任，不在 ACH 內設定 provider 監控或消耗額度。
