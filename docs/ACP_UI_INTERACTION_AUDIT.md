# ACP UI 交互与模态审计

状态：只读审计与目标形态/实施计划，**尚未实现**。基线：`main` HEAD `64836e089`，工作分支 `docs/ui-interaction-audit`。本文只新增/修改文档，不包含生产代码改动。

标识约定：**[F]** 表示直接从当前代码读到的行为事实；**[I]** 表示基于代码结构的推断或产品判断（尤其是用户频率、重要性和优先级）。所有目标方案都属于计划，不代表已落地或已合并其他分支的功能。

相关文档：[ACP_OPTIMIZATION_ROADMAP.md](ACP_OPTIMIZATION_ROADMAP.md)。

## 1. 结论与摘要

**[F] 问题不只是“弹窗太多”。** 当前 UI 只有一种非内联的承载机制：`dialog.Dialog` 接口加上 `Overlay` 栈。任何对话框打开后都是栈顶唯一接收者：键盘除特殊路径外全部交给对话框（`internal/ui/model/ui.go` `handleKeyPressMsg`、`handleDialogMsg`），鼠标在整屏注册一个 `Opaque: true` 区域（`internal/ui/model/ui.go:4416` 附近），因此对话框既吃掉全局键盘，也在整屏范围挡住鼠标、滚轮和 hover。结果是：一个局部选择、一次单行改名、或查看一个并行上下文，都被迫升级为完整上下文切换。

**[F] 当前非中心模态的例外只有几类：**

- **内联接管**：`QuestionForm` 与 `PlanHandoffInline` 不是 `Dialog`，而是放在 `activeInline` 中临时替换 composer（`internal/ui/dialog/inline_editor.go`、`ui.go` `openBatchFormDialog`、`openPlanHandoff`）。它们可以借 `Tab` 在编辑器与 chat 间切换，并在失焦时折叠；但并没有与主对话并行的 dock。
- **锚定菜单但仍走 Dialog 栈**：`MessageActions` 视觉上锚定在点击坐标并做屏幕钳制（`internal/ui/dialog/message_actions.go`），但仍继承 `Dialog`、进入 `Overlay`，所以键盘和整屏不透明鼠标行为仍是模态。
- **权限审批**：`Permissions` 一般是居中模态；带 diff 时变宽，`f` 可切全屏，窗口过小时强制全屏（`internal/ui/dialog/permissions.go` `dialogSize` / `Draw`）。
- 其余绝大多数交互面（Sessions、Models、Theme、MCP、Goal、Auth、Jobs、Subagent 等）都是标准居中模态，部分还是带多阶段状态的完整工作流，被压进单个弹窗。

**[I] 方向判断。** 对“必须马上做决定”的打断保留模态；对“查看/选择/轻编辑/并行上下文”改为锚定 popover、内联编辑、dock 侧栏或全屏设置场景。优先级最高的是 `SideQuestion/BTW` dock（主 composer 保持可用），其次是 `JobOutput` / `SubagentTranscript`（含内联 prompt）和 `Recap` 展开，再是高频轻选择（模型、推理强度、权限模式、主题、通知、Goal/队列行操作）与内联改名/队列编辑。

## 2. 现状机制与证据

### 2.1 Overlay 栈

- **[F]** `internal/ui/dialog/dialog.go:79` 定义 `Overlay`，内部是 `dialogs []Dialog` 切片；`OpenDialog` 追加到栈顶，`CloseFrontDialog` 移除栈顶，`BringToFront` 把指定 ID 移到切片末尾（`dialog.go`）。`Update`（`dialog.go:241`）只把消息交给最后一个 dialog，并可选吸收 grace period 内的按键；`Draw`（`dialog.go:318`）按顺序绘制所有 dialog，最后一个的 cursor 覆盖前面的返回值。
- **[F]** `OpenDialogWithGrace`（`dialog.go:145`）允许异步对话框在安静期内吞掉按键，主要用于权限请求；但没有任何“替换/挂起/排队”的层语义，调用方用 `OpenDialog`/`OpenDialogWithGrace` 时就是直接 push。
- **[F]** `Dialog` 契约很小：`ID`、`HandleMsg`、`Draw`；可选接口有 `LoadingDialog`、`BackdropCloser`、`HoverDialog`（`dialog.go` 顶部）。没有 modal/popover/dock/scene 的类别标记，也没有优先级字段。

### 2.2 键盘优先级与处理路径

- **[F]** `handleKeyPressMsg`（`ui.go:3299`）先处理全局快捷键，再走特殊规则：`SideQuestionID` 存在时 `ctrl+c` 交给对话框（`ui.go:3391`），否则 `Quit` 在“路由给任何 dialog”之前就打开退出确认（`ui.go:3397`）；随后才 `if m.dialog.HasDialogs() { return m.handleDialogMsg(msg) }`，即所有按键先给栈顶 dialog。
- **[F]** `activeInline` 只有在没有 dialog 时才在后续路径收到按键；打开 dialog 时 `Tab`、输入、粘贴等都不会到达内联编辑器。`PasteMsg` 也会优先给 `activeInline`（仅 editor focus 时），随后才处理普通消息。
- **[F]** `handleDialogMsg`（`ui.go:2657`）把 dialog 返回的 `Action` 翻译成 model 操作；多数 action 不包含“打开新模态前的替换策略”。

### 2.3 鼠标不透明区域、z-order 与 cursor

- **[F]** `internal/ui/mouse/mouse.go` 的 `Router` 按每帧绘制顺序注册区域，后注册者优先；`Opaque` 区域对未处理事件也消费事件，阻止落到下层。
- **[F]** `registerMouseRegions`（`ui.go:4210` 附近，具体 dialog 区域在 `ui.go:4416`）在前景 dialog 存在时向整屏推入 `ID: "dialog"`、`Opaque: true` 的区域，所有点击/拖拽/滚轮/hover 都先由它消费并转给 `dialog.Update`。因此即使 `MessageActions` 只是一个小菜单，它仍占住整屏指针路径。
- **[F]** `Draw`（`ui.go:3965`）最后绘制 `m.dialog.Draw(scr, scr.Bounds())`。当前 `Overlay.Draw` 会循环所有 dialog 并返回最后一个 cursor；而 `Draw` 本身只返回一个 `*tea.Cursor`。这意味着多层非模态表面、popover 与焦点同时存在时，cursor 归属仍是未建模问题。
- **[F]** `completions`、pills、sidebar rows、back-to-bottom、auto-recap、status-notice 等已迁移到 z-ordered router；但多数只是“区域命中 + 回调”，还没有通用的 focus/popover 生命周期。

### 2.4 Focus 枚举与 sidebar 耦合

- **[F]** `uiFocusState`（`ui.go:98`）只有 `uiFocusNone`、`uiFocusEditor`、`uiFocusMain`、`uiFocusSidebar` 四个值；会话状态也只有 `uiInitialize`、`uiLanding`、`uiChat`。焦点不是一组可嵌套、可恢复的表面栈，`activeInline` 也是独立字段而不是 focus 体系的一等成员。
- **[F]** 进入 sidebar 焦点要求 `m.sidebarScrollable`（`ui.go:3834` 附近，`FocusSidebar` 分支），并且 sidebar 内容重算后若不再可滚动，会把焦点强制退回 chat：`if m.focus == uiFocusSidebar && !m.sidebarScrollable { m.focus = uiFocusMain }`（`internal/ui/model/sidebar.go:188`）。这让“侧栏是否有可操作内容”和“侧栏能否滚动”绑定在一起，阻碍把 dock 作为常驻可聚焦表面。
- **[F]** sidebar 的键盘处理目前主要是滚动、`Activate` 打开默认 job/goal、切回 chat/editor；没有通用的 dock 内选择、tab、详情焦点模型。

### 2.5 Compact 阈值、无 dock 槽位

- **[F]** compact 阈值是宽度 `120`、高度 `30`（`ui.go:63`），进入 compact 后 sidebar 被隐藏，只留 header 和 details overlay。当前没有独立 dock 布局槽：`uiLayout`（`ui.go:5919` 附近）只有 `main`、`pills`、`editor`、`sidebar`、`status`、`sessionDetails`、`recap` 等矩形，`sidebarWidth` 为常量 `32`（`ui.go:5733` 附近），右侧区域未支持多面板/抽屉/分割。
- **[F]** 窗口变窄时已有的 fallback 是隐藏 sidebar / 切 compact；没有“dock 在窄屏退化为全屏抽屉/覆盖层并可返回”的模型。

### 2.6 Dialog 状态住在 dialog 对象里

- **[F]** 多个组件的业务状态直接存在 dialog 对象中：`SideQuestion` 持有 `turns`、`loading`、`pending`（`side_question.go:36` 附近）；`Session` 持有 `sessionsMode`（normal/updating/deleting，`sessions.go:29`）；`Theme` 持有 `mode` 与选中/重命名状态（`theme.go:27`）；`Permissions` 持有请求、选项、全屏状态（`permissions.go:63`）；`MessageActions` 持有 anchor/rect/rowRects（`message_actions.go:58`）；`Goal`、`QueueEdit`、`RenameSession`、`SubagentTranscript` 等也各自持有编辑中内容、加载/错误状态。
- **[F]** 这导致：关闭 dialog 时状态容易丢失或需要在 model 里再镜像一份（例如 `btwThreads` 与 dialog 内 `turns` 并存），对话框无法作为纯视图复用到 dock/scene，状态也无法跨窄屏 fallback 持久保留。

### 2.7 `ActionOpenDialog` 只关闭 Commands

- **[F]** `ActionOpenDialog` 处理位于 `ui.go:2705`：`m.dialog.CloseDialog(dialog.CommandsID)` 后调用 `openDialog(msg.DialogID)`，**不关闭调用它的其他 dialog**。从 Commands 发起的跳转正常，但从 Theme 等非 Commands 表面发起时就会把新 dialog 压在旧 dialog 上面。Theme 的 “new theme” 正是返回 `ActionOpenDialog{ThemeNewID}`（`theme.go:573`）。
- **[F]** `ActionEditTheme` 直接调用 `openThemeEditorDialog`（`ui.go:2901` 附近），没有先关闭 Theme；`ActionOpenSubagentPrompt` 直接 `openSubagentPrompt`（`ui.go:3119`），也没有先关闭 SubagentTranscript。嵌套栈由此产生。

## 3. 完整交互面清单

> 下表覆盖当前用户可触达的交互面（32 项，约 30 个主表面）。位置/行为列为 **[F]** 代码事实；“用户任务 · 频率 · 重要性”列为 **[I]** 推断，不是遥测数据。`Keep/Move/Hybrid` 是本文建议结论，详见第 4 节。

| # | 交互面 / 文件 / ID | 触发 | 当前形态与位置 | 阻塞 / 队列行为 | 用户任务 · 频率 · 重要性 [I] | 理想形态 | 结论 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | Commands / `dialog/commands.go` / `CommandsID="commands"` | `ctrl+shift+p` / `alt+p`、空 composer 输入 `/`、其他入口 | 居中模态；`FilterableList` + 命令分组 + 参数/原生命令；可带上下文子项 | 模态阻塞；Esc 关闭；可从 Commands 跳转其他 dialog（只关 Commands） | 发现并执行动作 · 高 · 高 | 保留模态命令面板；保持过滤、快捷键与 action 兼容 | Keep |
| 2 | Help / `dialog/help.go` / `HelpID="help"` | `ctrl+g`、帮助提示 | 居中模态；可搜索的帮助分组列表 | 模态阻塞；Esc 关闭 | 查快捷键/功能 · 中 · 中 | 保留模态；继续用搜索列表，避免为查帮助打断太久 | Keep |
| 3 | Sessions / `dialog/sessions.go` / `SessionsID="session"` | `ctrl+s`、Commands `switch_session` | 居中模态列表；行内 rename/delete 模式；选择后恢复会话 | 模态阻塞；异步刷新会更新已打开 dialog（`applySessionDialogEvent`） | 切换/管理会话 · 高 · 高 | 设置场景承载管理（重命名/删除/搜索/元数据），另设快速切换 popover/drawer；模式状态回 model | Hybrid |
| 4 | Models / `dialog/models.go` / `ModelsID="models"` | `ctrl+l`/`ctrl+m`、Commands `switch_model` | 居中模态列表；模型分组、当前标记 | 模态阻塞；提交 `ActionSelectConfigOption` 后关闭/报告 | 切模型 · 高 · 高 | 锚定在模型徽标/状态栏/composer 的 popover；保留搜索、当前标记、键盘回车 | Move |
| 5 | ConfigOption（Reasoning Effort）/ `dialog/models.go` / `ConfigOptionDialogID(option.ID)` | Commands “Reasoning Effort”（`effort`/`thinking` 别名） | 居中模态单选项列表（与 Models 共享列表实现） | 模态阻塞；提交后状态提示 | 切推理强度 · 中 · 中高 | 与模型同类的锚定 popover（可并排/最近使用记忆） | Move |
| 6 | FilePicker / `dialog/filepicker.go` / `FilePickerID="filepicker"` | `ctrl+f`（图片能力满足时）、Commands 附加图片 | 居中模态；目录/文件列表 + 预览 + 选择 | 模态阻塞；只读浏览选择，选中后附加图片 | 为 prompt 选图 · 中 · 中高 | 保留模态选择器；与图片能力门控一致 | Keep |
| 7 | Theme / `dialog/theme.go` / `ThemeID="theme"` | Commands “Themes”（`switch_theme`） | 居中模态 `FilterableList`；预览、行内 rename/delete 模式；“new”哨兵 | 模态阻塞；选择可实时预览，Esc 还原；可从内部打开 ThemeNew | 快速换肤/管理主题 · 中 · 中 | 快速切换用锚定 popover；主题管理/编辑放全屏设置场景 | Hybrid |
| 8 | ThemeNew / `dialog/theme_new.go` / `ThemeNewID="theme_new"` | Theme 的 new 哨兵、Commands `ActionOpenDialog` | 居中模态单行名称输入；继承当前主题 base | 通过 `ActionOpenDialog` 打开时叠在 Theme 上（模态阻塞叠加） | 创建用户主题 · 低 · 低中 | 变成设置场景/主题列表中的内联命名字段，不单独叠模态 | Move |
| 9 | ThemeEditor / `dialog/theme_editor.go` / `ThemeEditorID="theme_editor"` | Theme 的编辑动作（`ActionEditTheme` 直接打开）、Commands | 居中模态；palette 槽位列表/编辑、保存/还原 | 叠在 Theme 上（未先关 Theme）；模态阻塞；`ActionSaveThemePalette` 关闭自身并刷新 Theme | 精细调色 · 低 · 低中 | 全屏设置场景内编辑；预览/还原/保存语义保留 | Move |
| 10 | Notifications / `dialog/notifications.go` / `NotificationsID="notifications"` | Commands “notification style”项 | 居中模态 `FilterableList` 风格选项（auto/native/osc/bell/disabled） | 模态阻塞；选择即写配置并提示 | 设置通知方式 · 低 · 低 | 快速 popover + 设置场景的同组选项；复用持久化 | Hybrid |
| 11 | PermissionMode / `dialog/permission_mode.go` / `PermissionModeID="permission_mode"` | Commands “Permission” | 居中模态 `FilterableList`；普通/YOLO/Sysadmin 或 sideband presets | 模态阻塞；选择后写模式并提示 | 切权限模式 · 中 · 高 | 锚定 popover（与 `alt+y`/`shift+tab` 等快捷路径一致） | Move |
| 12 | MCPConfig / `dialog/mcp_config.go` / `MCPConfigID="mcp_config"` | Commands “MCP Servers” | 居中模态；列表 + 增删改字段/草稿/警告，鼠标可点字段 | 模态阻塞；保存后刷新列表并通过通知提示“new sessions only” | 管理 MCP server · 低 · 中 | 全屏设置场景：分区列表 + 详情表单 + 校验 + 脏状态保护 | Move |
| 13 | Auth / `dialog/auth.go` / `AuthID="auth"` | Commands “Authenticate”、认证流程 | 居中模态；方法列表/加载/错误/完成 | 模态阻塞；认证进行中不可做其他事；结束后通知并可能继续重试/打开 Models | 完成登录 · 低 · 高（阻塞能力） | 保留模态；加载与错误就地展示 | Keep |
| 14 | Permissions / `dialog/permissions.go` / `PermissionsID="permissions"` | agent 异步权限请求、Commands 入口（间接） | 居中模态；diff 视图可宽/全屏（`f` 切换，窗口过小强制全屏）；文件导航 + 选项按钮 | 模态阻塞；同一时刻只显示一个 Permissions，其他请求进 `permissionQueue` 并提示 “queued”；`OpenDialogWithGrace` 防误触 | 安全审批允许/拒绝/会话允许 · 高 · 最高 | 保留模态；带 diff 时全屏审批体验作为标准；队列反馈提升为持久 badge/pill | Keep |
| 15 | Goal / `dialog/goal.go` / `GoalID="goal"` | Commands “Goal…” | 居中模态；操作列表、创建/编辑目标输入、Clear 确认子视图 | 模态阻塞；提交 `ActionGoalControl` 后关闭并提示/刷新 | 创建/维护当前目标 · 中 · 中高 | sidebar/dock goal 行 + 锚定操作 popover + 场景/内联创建编辑 | Hybrid |
| 16 | QueueEdit / `dialog/queue_edit.go` / `QueueEditID="queue_edit"` | 展开队列面板的行编辑动作 | 居中模态单行 `textinput`；用 `singleLineText` 把空白折叠为单行 | 模态阻塞；背景可点关闭；提交 `ActionQueueEdit` | 修改排队 prompt · 中 · 中高 | 行内编辑或 composer takeover，保留多行/附件语义 | Move |
| 17 | Recap / `dialog/recap.go` / `RecapID="recap"` | `/recap`、Commands、点击自动 recap 行 | **自动 recap 行**是 composer 上方非模态 chrome 行（带关闭）；手动面板是居中模态，带加载/摘要/应用标题/复制/重试 | 手动模态阻塞；关闭时递增 `recapDialogGen`；自动行不阻塞输入 | 快速回顾/恢复上下文 · 中 · 中高 | 自动行保持；手动模式原地展开或进 dock，不遮挡主 composer | Hybrid |
| 18 | SideQuestion/BTW / `dialog/side_question.go` / `SideQuestionID="btw"` | `/btw` 原生别名、Commands `ActionSideQuestion` | 居中偏宽模态（自带输入、历史、答案、spinner、按钮）；保留 per-session turns；`ctrl+c` 特殊处理 | 模态阻塞；Open 时 `BringToFront`；`ctrl+c` 先取消/交对话框，不弹 Quit | 并行提问不污染主对话 · 中高 · 高 | 侧边 dock/分割面板，主 composer 保持可用；窄屏退化为全屏/覆盖层 | Move（最高价值） |
| 19 | SubagentTranscript / `dialog/subagent_transcript.go` / `SubagentTranscriptID="subagent-transcript"` | sidebar Agents 子行点击、Commands Agents picker | 居中模态 viewport；刷新/中断/`p` prompt；可关闭/滚动 | 模态阻塞；打开时先关同 ID 再 Load；错误内联 | 查看子 agent 进度/控制 · 低中 · 中高 | dock 面板/抽屉；子 agent 列表与详情同区；保留刷新/中断 | Move |
| 20 | SubagentPrompt / `dialog/subagent_prompt.go` / `SubagentPromptID="subagent-prompt"` | SubagentTranscript 中按 `p`（`ActionOpenSubagentPrompt`） | 居中模态 textarea；在 transcript 上再叠一层；提交成功关闭、失败保留草稿与错误 | 叠在 SubagentTranscript 上；模态阻塞；10s 超时 | 给子 agent 发后续指令 · 低中 · 中 | 子 agent dock 面板内的内联 composer，不弹第二层模态 | Move |
| 21 | JobOutput / `dialog/jobs.go` / `JobOutputID="job-output"` | sidebar Jobs 行点击、Commands Background Jobs（单个直接开） | 居中模态；实时输出、刷新、kill 交互；加载/错误状态 | 模态阻塞；关闭可能停止轮询；kill 需确认路径 | 查看/终止后台任务 · 中 · 中高 | dock/侧面板或分割详情，与任务列表并行；保留 live 输出与 kill 确认 | Move |
| 22 | Picker / `dialog/picker.go` / `PickerID="picker"` | Commands Background Jobs / Agents，且条目数 > 1 | 居中模态通用列表（标题 + 条目） | 模态阻塞；选中后 `ActionOpenBackgroundJob`/`ActionOpenSubagent` 并关闭自身 | 多任务/多 agent 时二次选择 · 低中 · 中 | 折叠进 dock 的列表/详情或统一命令面板查询，不再单独模态 | Move |
| 23 | MessageActions / `dialog/message_actions.go` / `MessageActionsID="message-actions"` | 右击 transcript block、chat focus 的 Actions 键 | **唯一锚定菜单**：按 anchor 绘制并 clamp 到屏幕，记录行矩形；但仍是 `Dialog` 栈成员，整屏 opaque mouse | 模态阻塞（整屏不透明区域 + 键盘独占）；Esc/外部点击关闭；动作按快照执行 | 复制/展开/最大化/预览/分叉/回退 · 高 · 高 | 保留锚定行形态与快照语义，改成真正的非模态 popover 机制（不阻断下层） | Keep 形态 / Move 机制（Hybrid） |
| 24 | MaximizedBlock / `dialog/maximized_block.go` / `MaximizedBlockID="maximized-block"` | MessageActions 的 Maximize | 居中轻量全屏/大尺寸阅读 lightbox，可滚动；背景关闭 | 模态阻塞；Esc/点击背景关闭；打开前关闭旧 MaximizedBlock | 阅读长 block/代码 · 中 · 中 | 保留模态阅读 lightbox；与 ImagePreview 统一 lightbox 行为 | Keep |
| 25 | ImagePreview / `dialog/image_preview.go` / `ImagePreviewID="image-preview"` | 点击聊天图片、MessageActions Preview Image | 居中 lightbox 卡片；画廊左右切换、标题元数据、图片按尺寸加载 | 模态阻塞；点击背景/箭头行为；Esc 关闭；异步 resize/加载 | 放大查看图片 · 中 · 中 | 保留模态 lightbox | Keep |
| 26 | Info / `dialog/info.go` / `InfoID="info"` | 点击 error/warn status notice、Commands Session Status / Token Usage | 居中只读小模态，body 可多行；Enter/Esc/q/背景关闭 | 模态阻塞；同一时刻复用/置前 `InfoID` | 查看状态/用量/错误详情 · 中 · 中 | 短事实走 status/toast/inline notice；长详情可选 dock 展开；不再单独打断 | Hybrid |
| 27 | RenameSession / `dialog/rename_session.go` / `RenameSessionID="rename_session"` | Commands 会话重命名路径（`ActionOpenRenameSession`） | 居中模态单行输入，空标题校验，背景关闭 | 模态阻塞；提交 `ActionRenameSession` 保存后关闭 | 重命名会话 · 低中 · 中 | 会话标题/列表行内 rename 编辑（复用 Sessions 模式 UI），不弹出模态 | Move |
| 28 | RewindConfirm / `dialog/rewind_confirm.go` / `RewindConfirmID="rewind-confirm"` | MessageActions Rewind here、会话 cut 路径 | 居中模态确认；默认 Cancel，需显式选择；背景不关闭 | 模态阻塞；确认后关闭并执行 rewind | 丢弃某轮前后的破坏性确认 · 低 · 高 | 保留模态确认，维持安全默认与显式选择 | Keep |
| 29 | Quit / `dialog/quit.go` / `QuitID="quit"` | `ctrl+c`、composer 发送 `exit`/`quit` | 居中模态确认；已有则 `BringToFront` | 在 dialog 路由之前打开，可叠在任意非 SideQuestion dialog/内联态上 | 退出应用 · 低 · 高（误触代价高） | 保留模态确认，但明确优先级与替换策略，避免叠加在审批/问题上 | Keep |
| 30 | Arguments / `dialog/arguments.go` / `ArgumentsID="arguments"` | 带参数的 agent/custom command（`ActionRunCustomCommand`） | 居中模态多字段表单，校验必填项后返回 action | 命令执行时 `CloseFrontDialog` 后压入 Arguments；模态阻塞 | 填写命令参数 · 低中 · 中 | 保留模态表单；校验/快捷键/鼠标一致；不与其他 workflow 混用 | Keep |
| 31 | QuestionForm / `dialog/question_form.go` / 非 Dialog，`activeInline` | agent 异步 question batch/单问题 | **内联 composer takeover**：多问题 tab + Confirm、可折叠（`CollapsibleInlineEditor`）、鼠标/粘贴支持；非 Overlay | 不阻塞 global 键路径：`Tab` 可把焦点移到 chat 并折叠，回到 editor 继续；不在 Dialog 栈 | 回答 agent 澄清问题 · 中 · 高 | 保留内联形态并复用为本地多步表单/编辑器的模式；避免新增模态 | Keep（内联） |
| 32 | PlanHandoffInline / `dialog/plan_handoff_inline.go` / 非 Dialog，`activeInline` | plan 模式运行结束出现 ready marker | **内联 composer takeover**：开始编码 / 编码 YOLO / 修改计划（带可编辑反馈 textarea、选择/鼠标/按钮命中） | 非 Dialog；失焦可折叠；确认回调切换模式/继续；Esc 关闭保留 pending plan 可重开 | 计划完成后的关键决策 · 低中 · 高 | 保留内联形态；抽取按钮/输入/命中几何供其他轻表单复用 | Keep（内联） |

## 4. Keep / Move / Hybrid 决策

> 以下为 **[I]** 目标决策。原则：打断性决策保持模态；并行上下文进 dock；轻选择进锚定 popover；单行/短文本修改就地内联；复杂管理进全屏设置场景；无需决策的反馈走 status/toast/notice。

### 4.1 保持模态（Keep modal）

- `Permissions`：尤其带 diff 的审批，保留居中到全屏的审批模态、文件导航、选项按钮、`f` 全屏与安全默认；只把排队反馈移出模态。
- `Quit`、`RewindConfirm`：破坏性/不可逆确认，保留显式选择与默认安全项；需要与 Permissions 等定义明确的优先级/替换策略（见第 5 节）。
- `Auth`：需要专注的登录流程，保留模态与加载/错误状态。
- `ImagePreview`、`MaximizedBlock`：阅读型 lightbox，保留模态/背景关闭/滚动或画廊切换。
- `Commands`、`Help`、`FilePicker`、`Arguments`：高频、单任务、需要完整键盘焦点或精确选择/输入的命令面板、帮助、选图、参数表单，保留模态。
- `MessageActions`：保留**锚定菜单形态**与快照语义；但实现机制应从 `Dialog` 栈迁移为真正的非模态 popover（第 6、10 节）。
- `QuestionForm`、`PlanHandoffInline`：保留内联 composer takeover 形态，并作为可复用内联模式；不要改成居中模态。

### 4.2 移到 dock / 侧面板 / 抽屉 / 分割（Move to dock）

- `SideQuestion/BTW`：**最高价值**。主 composer 与 transcript 保持可用；打开 dock 时聚焦到 BTW 输入，失焦后可直接回主输入；窄终端 fallback 为全屏/覆盖层，不丢失会话级线程。
- `Recap`：保留现有自动 recap 行（非模态 chrome 行已经正确）；手动打开时在行下方原地展开或进入 dock 面板，避免整个模态遮挡主对话。
- `JobOutput`：从居中模态改为 Jobs dock 的详情/分割面板，保留实时输出与终止确认。
- `SubagentTranscript`：改为 Agents/Subagents dock 或抽屉；把 `SubagentPrompt` 做成面板内联 composer，删除第二层模态。
- `Info`（长详情，可选）：短状态/错误走 status/notice；确需长文本时可在 dock/详情面板展示，不作为常规打断。

### 4.3 移到锚定 popover / menu（Move to anchored popover）

- `Models`、`ConfigOption/Reasoning Effort`：锚定到模型/状态栏/设置入口的轻量单选 popover，保留过滤、当前项标记、键盘选择和回车应用。
- `PermissionMode`、`Notifications`、`Theme` 快速切换：锚定 popover，保留现有选项与持久化行为。
- `Goal` 行操作、队列/子 agent 行操作：统一用行锚定操作菜单；破坏性动作仍打开确认模态。
- `MessageActions`：把现有锚定菜单改造成真正的非模态 popover；当前实现可直接复用 anchor clamp 与 rowRects 命中几何。

### 4.4 移到内联编辑（Move to inline editing）

- `RenameSession`：会话列表/标题行内 rename，复用 Sessions 当前行内输入视觉与提交/取消语义，但状态回 UI model。
- `QueueEdit`：队列行内编辑或 composer takeover。当前模态是单行 `textinput` 且把换行折叠，存在丢失多行/附件语义的风险；目标必须保留多行和附件/ token 预览语义，必要时用 composer takeover。
- `Goal` 创建/编辑字段：在目标行/面板内联输入目标文本、轮次/动作字段，不再弹完整表单模态。
- `ThemeNew`：作为主题管理场景内的内联命名字段（不再单独叠在 Theme 上）。

### 4.5 移到全屏设置 / 场景（Move to settings scene）

- `MCPConfig`：全屏设置场景，分区列表 + 详情字段表单 + 校验 + 未保存更改保护；保存/删除提示仍走通知。
- `ThemeEditor` / `ThemeNew`：主题管理场景内的编辑器与新建流程，保留实时预览、还原、保存、重命名/删除模式。
- `Notifications`：完整设置场景中的一组选项；快速切换另走 popover，二者共享同一配置读写。
- `Sessions` 管理（Hybrid）：全屏场景负责搜索、恢复、重命名、删除、元数据；同时保留/新增一个轻量快速切换入口（popover/drawer）。
- `Theme` 管理（Hybrid）：快速换肤 popover + 场景中的主题管理/编辑/删除/还原。

### 4.6 移到 status / toast / inline notice

- `Info`：状态、token 用量、错误摘要放到 status/notice；错误详情可点击展开（复用现有 `status-notice` 命中与 `Status.Show` TTL）；长内容再进 dock/详情，不默认弹模态。
- 权限队列反馈：将当前的短时 “queued” 提示升级为持久 badge/pill（显示等待数量/工具名/超时），减少模态叠加与信息丢失。
- agent identity 通知：`/agent` 已走 chat local notice / status，形态正确，继续作为 notice 模式参考。

### 4.7 Picker 折叠

- `Picker`（Background Jobs / Agents 的二次选择）折叠进对应 dock 的列表-详情视图，或复用统一命令面板查询；不再为“多个条目”单独弹一个居中列表模态。

## 5. 嵌套弹窗问题

**[F] 当前可复现/由代码结构必然产生的叠加路径：**

1. **Theme → ThemeNew**：`Theme.activateSelected` 对 “new” 哨兵返回 `ActionOpenDialog{ThemeNewID}`（`theme.go:573`）；`ActionOpenDialog` 处理只关闭 `CommandsID`（`ui.go:2705`），Theme 留在栈中，ThemeNew 压在上面。
2. **Theme → ThemeEditor**：`ActionEditTheme` 调用 `openThemeEditorDialog`（`ui.go:2901` 附近），没有关闭 `ThemeID`；ThemeEditor 叠在 Theme 上。
3. **SubagentTranscript → SubagentPrompt**：`SubagentTranscript.HandleMsg` 的 Prompt 键返回 `ActionOpenSubagentPrompt`（`subagent_transcript.go:293`）；handler 调用 `openSubagentPrompt`（`ui.go:3119`），只检查是否已有 SubagentPrompt 并置前，不关闭 transcript，于是第二层 Modal 叠在第一层上。成功时关闭 prompt 并刷新 transcript，失败时 prompt 保留草稿并显示错误。
4. **`ctrl+c` 把 Quit 叠在任意非 SideQuestion 对话框上**：`handleKeyPressMsg` 先特判 `SideQuestionID` 的 `ctrl+c`（`ui.go:3391`），然后在 `m.dialog.HasDialogs()` 路由之前处理 `Quit`（`ui.go:3397`）；`openQuitDialog` 直接 `OpenDialog` 或 `BringToFront`（`ui.go:7018` 附近）。因此 Quit 会叠在 Permissions、Commands、Theme 等之上；对 `activeInline`（QuestionForm/PlanHandoffInline）也会因先截获 `ctrl+c` 而弹出退出确认。
5. **Permissions 通过 `OpenDialogWithGrace` 叠栈**：`showPermissionsDialog` 直接 `OpenDialogWithGrace(permDialog)`（`ui.go:7258` 附近）；`openPermissionsDialog` 只在已存在 `PermissionsID` 时排队，不检查是否打开了其他模态，因此权限请求可以在 Commands/Theme 等之上开启；`handlePermissionNotification` 关闭当前 Permissions 后调用 `showNextQueuedPermission`，也会把下一个权限请求压到当时可能已打开的其他模态之上（例如用户已在 Permissions 上叠了 Quit）。
6. **`ActionOpenDialog` 只关闭 Commands**：任何非 Commands 来源使用该 action 都会保留调用者，形成隐式嵌套；反之，一些 handler 又显式 `CloseDialog`/`CloseFrontDialog`，替换策略分散且不一致。

**[I] 需要的显式策略：**

- 为模态定义优先级/层：例如 `BlockingApproval (Permissions)`、`DestructiveConfirm (Quit/RewindConfirm)`、`Security (Auth)`、`FocusedTask (Commands/Help/FilePicker/Arguments)`、`Lightbox (ImagePreview/MaximizedBlock)`；同层默认替换或排队，不隐式堆叠。
- 引入显式的打开语义：`Replace`、`PushChild`（只允许白名单父子，如参数表单）、`QueueBehind`（权限请求）。`ActionOpenDialog` 不再靠“关掉 Commands”这一特判表达跳转，而由打开动作声明替换目标；设置场景内导航不产生新 Dialog。
- **Quit 优先级**：`ctrl+c` 不应在 Permissions/问题表单上打开可被压住的 Quit；可规定 Quit 替换当前瞬态选择器并记住返回，或仅在无阻塞审批时直接确认；无论哪种都必须唯一、可见、不可被其他模态覆盖。若 Permissions 正在等待，退出仍需经过显式确认并说明会取消/拒绝什么。
- **Permissions 队列**：权限请求不覆盖用户正在填写的模态；作为持久 badge/pill 排队，待当前表面稳定或用户主动进入时展示；`showNextQueuedPermission` 不得在其他模态之上偷偷 push。已显示 Permissions 时新请求继续排队并更新计数。
- 添加回归测试覆盖上述链：打开 Theme 后新建主题应替换而非叠加；Subagent prompt 不再是独立 dialog；Quit 后不会出现“Quit 上面再压 Permission”。

## 6. 架构约束与通用基建

> 以下为 **[I]** 目标架构约束，基于现有 `mouse.Router`、`Overlay`、`activeInline` 等机制演进，不要求一次性重写。

### 6.1 Surface 分类

统一 surface taxonomy，明确每类在键盘、鼠标、绘制、生命周期上的契约：

- **Modal**：阻塞性任务/确认/lightbox/命令面板；独占键盘，整屏 opaque 鼠标；Esc 关闭；单实例/优先级明确；禁止隐式嵌套。
- **Popover**：锚定到触发点或行，屏幕内 clamp，外部点击/Esc 关闭；仅自身矩形参与指针路由（非 opaque 整屏）；保留下层可见与上下文；不承载长流程/多字段编辑。
- **Dock**：常驻侧边/抽屉/分割面板，可与主区域并行；可聚焦/失焦，宽度受限，窄屏有明确 fallback；状态按 session 持久。
- **Scene**：全屏管理页面（设置/主题/MCP/会话管理），内部可有导航、列表-详情、内联编辑、局部确认；不弹出叠加模态。
- **Inline**：行内编辑或 `activeInline` composer takeover；Enter/确认、Esc/取消、校验内联；多行/附件需求走 composer takeover。
- **Notice / Toast / Status**：无需决策的反馈；TTL 区分 info/warn/error；可点击展开详情；持久 badge/pill 用于等待队列。
- **Lightbox**：模态的阅读/media 子类（ImagePreview/MaximizedBlock），保留整屏/居中阅读行为。

### 6.2 统一 focus / Esc 阶梯

- 把 focus 从当前仅 `uiFocusEditor`/`uiFocusMain`/`uiFocusSidebar` 的枚举扩展为“活跃 surface + 内部焦点 + 返回栈”：focus 可落在 composer、chat、dock、popover、scene 字段/列表，并记录失焦前的归属。
- Esc 统一从最内层开始：字段/行内编辑 → popover → 局部展开/详情 → dock 失焦返回主 composer/chat；modal 在其生命周期内独占 Esc；若存在阻止丢失的未保存更改，用场景内联确认而非新模态。
- `Tab`/`shift+tab`、点击聚焦、焦点返回必须与键盘同一路径（复用 `keyPressMsgFromBinding` 或等价 action 路由），避免点击改焦点而键盘路径分裂。
- `activeInline` 纳入 focus/surface 体系，保留其现有 collapse/reopen 语义。

### 6.3 鼠标 z-order 与 cursor 归属

- 继续使用 `mouse.Router` 的“按绘制顺序、后者优先”模型；只有 modal/临时 lightbox 整屏 `Opaque`。popover 只注册自身矩形，dock/scene 正常注册内部区域，外部点击可落到下层。
- 点击必须走与键盘相同的 focus/动作路径；overlay/dock/popover 的命中矩形在 Draw 时写入并随 frame 失效。
- **Draw 只返回一个 cursor**：由统一的 surface/focus 管理器选择当前拥有光标的表面（modal 最优先，否则聚焦的 popover/dock/inline/scene，最后才是 composer/chat），避免多个组件各自返回 cursor 互相覆盖（当前 `Overlay.Draw` 循环返回最后一个）。

### 6.4 Sidebar/Dock 焦点与滚动解耦

- 去掉“`sidebarScrollable` 才允许 `uiFocusSidebar`、不可滚动就强制回 chat”的耦合（`sidebar.go:188`、`ui.go:3834` 附近）；是否有可聚焦项（job/subagent/goal 行、dock tab）决定能否聚焦，滚动只是后续导航副作用。
- 侧栏/dock 采用“选中行 + 虚拟滚动偏移”模型，键盘上下/Home/End/Activate 与点击命中共享行几何；点击不抢走主编辑器焦点，除非显式聚焦 dock。
- 为 dock 增加 tab/分区的焦点切换与关闭/折叠动作，避免再靠 `pills` 临时状态。

### 6.5 Dock 布局、宽度与窄屏 fallback

- 在 `uiLayout` 中加入通用 dock/抽屉槽位，而不是把 `sidebarWidth=32` 写死；宽度按终端宽度 clamp（例如舒适宽度到最小宽度），支持右侧 dock、抽屉或与主区等分。
- 复用现有 compact 阈值（`120x30`）作为退化参考，但阈值需通过真实终端测试确定；窄屏时 dock 自动退化为**全屏抽屉/覆盖层**（同一内容组件、保留状态与返回键），Esc/Back 回到原焦点，不丢失输入草稿。
- 多面板（BTW / Jobs / Agents / Recap）有明确的并列/切换规则，避免在窄屏同时挤压 chat 和 composer 到不可用。

### 6.6 状态所有权

- 把业务状态从 dialog 对象迁到 UI model/workspace/按 session 的 store：例如 BTW turns/loading/pending、Sessions 列表选择与 rename/delete 状态、Theme 预览/编辑状态、Goal 当前值、队列编辑草稿、SubagentTranscript 滚动/加载、Permissions 队列与当前请求。
- Dialog/dock/popover/scene 组件尽量变成“由 state 渲染 + 返回 intent/action”的视图；保留现有 `Action*` 消息作为兼容边界，内部不再各自维护一份镜像状态。
- 关闭/切换表面、重连/会话切换、窄屏 fallback 时状态仍正确；避免 `btwThreads` 与 dialog 内部 `turns` 这类双份真相。

### 6.7 可复用的通用基建

- 复用 `list.FilterableList`（`internal/ui/list/filterable.go`）做过滤列表；`dialog.NewRenderContext`（`dialog/common.go:569`）统一标题/列表/帮助布局；`common.HitButtonIndex`（`internal/ui/common/button.go:117`）做 compositor 按钮命中。
- 复用 `MessageActions` 的 anchor clamp 与 `rowRects` 命中几何到 popover；复用 `nativeQueueActionSpan`（`model/native_queue.go:63`）与 pills 的展开行几何到队列/行操作；复用 `sidebarJobRow`/`sidebarSubagentRow` 等行几何到 dock。
- 复用 `Status.Show` 的 TTL/错误更长展示语义（`model/status.go:120`）和 `clickStatusNotice`（`ui.go:4789`）做可展开通知；复用 `activeInline`（`InlineEditor`/`CollapsibleInlineEditor`/`ResizableInlineEditor`）和 `mouse.Router` 而不是另造路由。
- 保持 `question_choice_base`/`choiceList`、composer token 预览与附件网格等现有输入能力在复用时的可访问性与鼠标支持。

## 7. 可复用的现有非模态模式

**[F] 这些实现已经存在，应作为目标形态的积木而不是重写：**

- **`InlineEditor` / `CollapsibleInlineEditor` / `ResizableInlineEditor`**（`internal/ui/dialog/inline_editor.go`）：定义替换 composer 的交互、帮助绑定、纯宽度高度计算、折叠表现、`SetWidth`、README 级契约；是 dock 内联编辑/场景内联表单的基础。
- **`QuestionForm` 折叠表单**（`question_form.go`）：多问题 tab + Confirm、`CollapsibleInlineEditor`、鼠标点击/选择/粘贴；已证明 composer takeover 能承载复杂输入。
- **`PlanHandoffInline`**（`plan_handoff_inline.go`）：choice 按钮 + 可编辑反馈 textarea + `HitButtonIndex` + 鼠标选择/提交 + 回调；可抽为通用轻量 choice/inline form 组件。
- **`MessageActions` 锚定几何**（`message_actions.go`）：anchor 屏幕内 clamp、`rect`/`rowRects`、hover/keyboard 选中、快照动作；去掉 Dialog 栈副作用即可成为 popover。
- **completions 锚定弹层**（`model/ui.go` 的 `completionsArea` 与 router 区域）：锚定、hover/点击/滚轮、opaque 仅自身矩形、关闭生命周期；可参考其定位与路由方式。
- **pills 展开队列行操作**（`native_queue.go` 的 `nativeQueueActionSpan` 等）：行文本 span 到屏幕矩形、hover/click、操作分发；可直接迁移为队列行 popover 锚点。
- **sidebar 行与命中区域**（`registerSidebarMouseRegions`、`sidebarSubagentAt`/`sidebarJobAt`/`sidebarGoalAt`）：虚拟滚动下的行几何和点击不抢焦点语义；适合改造成 dock 行选择基础。
- **自动 recap 行**（`recap.go` `drawAutoRecap`、`recapRowArea`/`recapDismissArea`）：在 composer 上方占位、hover、点击展开、关闭按钮；是“非模态 chrome 行”的正确样本。
- **Status TTL 与 `clickStatusNotice`**（`status.go`、`ui.go:4789`）：info/warn/error TTL 区分、错误可展开详情、鼠标命中；用于 toast/notice 与权限队列 badge 的持久化反馈。
- **chat notice（`/agent`）**（`agent_identity.go`、`chat/notice.go`）：本地报告作为 transcript notice，不弹模态、不发送给 agent；其他本地说明可复用。
- **Sessions / Theme 行内 rename/delete 模式**（`sessions.go`、`sessions_item.go`、`theme.go`）：行内 `textinput`、确认视觉、键盘/鼠标提交与取消；状态需迁移到 model 后可直接复用于会话/主题行内编辑。
- **Permissions 全屏/lightbox 能力**（`permissions.go` `dialogSize`/`Draw`、`common.CenterRect`、`DrawCenterCursor`）：窗口过小强制全屏、diff 模式全屏按钮、背景滚动隔离；是保留模态 surfaces 的标准。
- **composer 附件网格与 token 预览**（`attachments/composer_grid.go`、`model/composer_attachment_tokens.go`）：图片缩略图、附件行/token 光标处理；≥2 行或多附件编辑应走 composer takeover 这一套，而不是单行 dialog。

## 8. 目标交互形态规则

> **[I]** 选择形态时的判定规则；实现时可作为 PR 检查清单。

### 8.1 Modal

- 适用于：需要立即注意并阻止其他操作的决定/确认（Permissions、Quit、RewindConfirm、Auth）、精确选择与单任务输入（Commands、Help、FilePicker、Arguments）、专注阅读（ImagePreview、MaximizedBlock）。
- 规则：独占键盘；整屏 opaque mouse 防止点击穿透；Esc/确认语义清晰；默认焦点安全（破坏性操作为 Cancel）；单实例/唯一栈顶；**禁止在业务流程里无提示嵌套**；长流程（设置、列表管理、编辑、并行上下文）不应塞进 Modal。
- 子类：`Permission fullscreen diff` 保留居中到全屏；`lightbox` 保留背景关闭与滚动/切换。

### 8.2 Anchored popover / menu

- 适用于：从固定触发点或某行弹出的短选择/操作（Models、Effort、PermissionMode、Notifications 快速切换、Theme 快速切换、Goal/队列/子 agent 行操作、MessageActions）。
- 规则：锚定触发元素/指针，屏幕边缘 clamp；只在自己的矩形内消费鼠标（非 opaque 整屏）；Esc/外部点击关闭；上下/回车/点击一致；单列轻量，最多短过滤；不承载多字段表单或长说明；窄屏放不下时退化为全屏列表/抽屉并保留返回。
- MessageActions 保留打开时文本快照与动作时机语义；破坏性动作（Rewind）在 popover 选择后仍进入确认模态。

### 8.3 Inline actions / edit

- 适用于：单行/短字段或行级操作（RenameSession、QueueEdit 的轻量路径、Goal 字段、ThemeNew 命名、行内确认/删除）。
- 规则：就地编辑，Enter 提交、Esc 取消、失焦/校验错误内联显示；Tab/Shift+Tab 移动字段，输入法/粘贴/选择不支持被截断；保留原有光标与撤销语义。
- 多行文本、附件、token 预览、需全键盘编辑器的场景（QueueEdit 当前存在丢失多行/附件语义的风险）使用 composer takeover 而非单行输入；与 `activeInline` 折叠/恢复集成。

### 8.4 Dock panel

- 适用于：与主任务并行的上下文：BTW、Recap 详情、JobOutput、SubagentTranscript/SubagentPrompt、Jobs/Agents 列表-详情。
- 规则：默认不遮挡 chat 与 composer；宽度有上下界并随终端调整；可聚焦/失焦，焦点返回记录清楚；按 session 持有状态，切换会话不串数据；提供关闭/折叠与标题/状态；内部可用列表-详情/内联 composer，不弹第二层模态；窄屏 fallback 为全屏抽屉/覆盖层而非丢弃功能。
- 不与模态争抢：有阻塞 Modal 时模态在顶层；权限请求排队时用 badge/pill 提示。

### 8.5 Fullscreen scene

- 适用于：复杂、多字段、需要导航和保存语义的管理（MCPConfig、ThemeEditor/ThemeNew、Notifications 设置、Sessions 管理、Theme 管理）。
- 规则：替换主工作区而非在栈上再压一层；内部导航（分区/列表-详情/搜索）；保存/取消/未保存保护清晰；确认用场景内联确认或 popover，不嵌套 Modal；保留快捷键帮助与鼠标全 parity；Esc 逐级返回/退出，最后回到原 chat/composer。

### 8.6 Toast / status / notice

- 适用于：无需用户立即决策的反馈：命令结果、保存成功/失败、复制结果、权限排队、自动 recap、agent identity 报告、可展开错误摘要。
- 规则：不抢键盘焦点；TTL 分级（info 默认短、warn 较长、error 更长，复用 `Status.Show`）；不承载唯一可发现的操作入口（除可展开详情）；需要持续等待的队列使用持久 badge/pill 并显示数量/工具名，解决时更新/清除；详情可点击打开 notice/dock，不重新弹阻塞小模态。

## 9. 优先级切片与实施计划

> **[I]** 计划尚未实施；每个切片应可独立编译、测试、语义提交，保持现有 dialog ID/action/快捷键兼容。工作量用 S/M/L/XL 估计。

| 切片 | 内容 | 影响范围 | 工作量 | 依赖 | 主要风险 | 验收要点 |
| --- | --- | --- | --- | --- | --- | --- |
| P0-1 | Surface / focus 基础：surface 分类与焦点/返回栈、统一 Esc 阶梯、popover/dock 路由与单 cursor 归属、显式 modal 优先级与替换策略、状态迁出 dialog 的接口骨架 | `ui.go`、`dialog/dialog.go`、`mouse`、`uiLayout` | L | — | `ui.go` 是热点文件，易破坏既有鼠标/键盘测试与键绑定 | 现有所有 ID/动作仍可用；新增单测覆盖焦点/Esc/层级/cursor；无生产行为回归 |
| P0-2 | BTW dock：SideQuestion 改右 dock/抽屉（或分割），主 composer 可用，焦点切换/窄屏 fallback，`ctrl+c` 语义与 queue/quit 策略 | `side_question.go`、`model/side_question.go`、layout/dock 基础设施 | M–L | P0-1 | 状态从 dialog 迁出导致线程丢失；窄屏挤压 composer | 打开 BTW 输入时主 composer 仍可点击聚焦；Esc 返回；窄屏可完整使用；跨会话不串线程 |
| P0-3 | Recap/Jobs/SubagentTranscript dock + 内联 prompt：手动 recap 原地/dock 展开；JobOutput dock 详情；SubagentTranscript dock + SubagentPrompt 内联 composer；折叠 Picker 到 dock 列表/详情 | `recap.go`、`jobs.go`、`subagent_transcript.go`、`subagent_prompt.go`、`sidebar_*.go`、`session_picker.go` | L | P0-1（可复用 P0-2 dock 基建） | dock 多面板布局/滚动几何复杂；live job/子 agent 加载竞态 | 无第二层 SubagentPrompt 模态；Jobs 输出持续刷新且 kill 安全；Recap 不再遮 composer；Picker 路径仍可达 |
| P0-4 | 内联编辑：RenameSession 行内、QueueEdit 行内或 composer takeover（保留多行/附件）、Goal 创建/编辑字段、ThemeNew 命名字段 | `rename_session.go`、`queue_edit.go`、`goal.go`、`theme_new.go`、相关 model 状态 | M | P0-1 | QueueEdit 单行折叠语义变更需测试；Goal 后端控制 action 兼容 | 多行 queue prompt 往返不丢失；取消/校验/鼠标/键盘一致；旧 action 仍处理 |
| P0-5 | 锚定 popovers：MessageActions 真非模态机制、Models/Effort、PermissionMode、Notifications/Theme 快速切换、Goal/队列/子 agent 行操作 | `message_actions.go`、`models.go`、`permission_mode.go`、`notifications.go`、`theme.go`、行几何 | L | P0-1、P0-3（行操作锚点可复用） | 非模态 popover 下层点击/焦点与现有 mouse router 交互复杂；锚定在屏幕边缘被截断 | 右击/键盘打开 menu 不吞整屏；下层可点击/输入（除按键归属约定）；边缘 clamp；复制/快照/预览/分叉/回退行为不变 |
| P1 | 设置场景与反馈整合：MCPConfig、ThemeEditor/ThemeNew、Notifications、Sessions 管理（Hybrid）进入全屏场景；Info 短反馈归 status/notice；权限队列持久 badge/pill；长 Info 可选 dock | `mcp_config.go`、`theme_editor.go`、`sessions.go`、`notifications.go`、`info.go`、`status.go`、权限队列 | L–XL | P0-1、P0-4（内联字段）、P0-5（popover 快速入口） | 设置保存/未保存保护/配置写入竞态；modal→scene 的键盘帮助与鼠标范围变化 | 场景内保存/取消/返回完整；无嵌套模态；权限队列提示持久可查；现有命令/快捷键仍打开等价入口 |
| P2 | Cleanups / Voice：清理遗留旧 dialog 分支与死代码、统一 Help/命令面板与 picker 折叠；如后续引入 Voice/其他输入增强，复用同一 surface/focus/notice 层 | 全 UI 文档与清理相关代码 | S–M | P0/P1 稳定 | 兼容旧 action 的别名/测试残留 | 删除已无调用的旧路径前全量测试；文档/快捷键/帮助同步；Voice 不做独立叠加表面 |

### 9.1 逐步兼容策略

- **保留旧 ID / action / shortcut 作为 fallback**：`ActionOpenDialog`、现有 `*ID` 常量、`dialog` 包的 `Action*` 消息以及命令面板/快捷键路径在迁移期继续识别；新表面接收相同 action 语义，旧 Modal 可暂作窄屏或开关 fallback。
- **先迁状态，再换壳**：P0-1/P0-2 先把 BTW、Goal、QueueEdit 等状态迁入 model/workspace，再替换渲染表面，避免双份状态和丢草稿。
- **窄终端 fallback**：dock/popover 在宽度不足时渲染为全屏覆盖/抽屉或列表，复用同一组件和原生 action；Esc/返回恢复原焦点；测试覆盖 `120x30` 附近及更小尺寸。
- **不破坏 mouse / keyboard / help**：每个表面保持点击与键盘触发同一 action；更新 `ShortHelp`/`FullHelp` 与状态栏提示；为鼠标命中、边缘 clamp、焦点返回、滚动加回归测试；沿用 roadmap 的验证流程（构建、包测试、`gofmt`、语义提交、必要时 full suite）。
- **一次只改一个热点**：`ui.go` 的焦点/路由改动串行集成；每个切片结束时运行 `git diff --check` 和相关包测试，集成后做完整测试与手工 Rex pane 检查。

## 10. 保持模态清单与重点 UX Specs

### 10.1 Keep-modal 清单

| 表面 | 保留原因 | 必须保持的行为 | 允许的改进 |
| --- | --- | --- | --- |
| Permissions（diff fullscreen） | 安全审批必须阻断且清晰确认 | 居中简单请求；diff 宽屏/`f` 全屏；小窗口强制全屏；文件导航；显式允许/拒绝/会话允许；默认安全；等待队列计数提示 | 队列反馈改持久 badge/pill；明确优先级/不可被 Quit 以外意外覆盖；优化键位帮助与间距 |
| Quit | 防误退出的破坏性确认 | 显式确认；默认安全；单一可见实例 | 优先级/替换策略（不叠在审批/问题上）；可说明将中断的运行/权限请求 |
| RewindConfirm | 不可逆历史裁剪/回退 | 显式选择，默认 Cancel；背景不关闭；确认后执行 rewind | 文案/上下文摘要清晰；保持焦点默认安全 |
| Auth | 专注登录，避免半途失焦 | 方法选择、加载、错误、成功反馈；重试/继续流程 | 可复用统一加载/错误组件；不叠新模态 |
| ImagePreview | 专注查看图片，需要整屏/画廊交互 | 居中 lightbox、前后切换 clamp、Esc/背景关闭、异步加载/尺寸刷新 | 与 MaximizedBlock 共享 lightbox 样式/帮助；无障碍/尺寸提示 |
| MaximizedBlock | 长文本/代码的专注阅读 | 居中大视图/滚动、Esc/背景关闭、关闭旧实例 | 与 ImagePreview 统一容器；可保留来源 block 的返回位置 |
| Commands | 单任务全局动作入口，需完整焦点 | 模态过滤列表、分组/快捷键/上下文命令、Enter 执行、Esc 关闭 | 继续与 popover/dock/scene 入口对齐；避免从内部造成意外嵌套（显式替换） |
| Help | 单任务查询，键盘/搜索优先 | 模态分组搜索、短帮助同步、Esc 关闭 | 继续完善搜索/分组；不改成并行 dock |
| FilePicker | 精确选图，需列表/预览焦点 | 图片能力门控、目录/文件列表、预览、选择/取消 | 保持鼠标与键盘一致；复用统一列表组件 |
| Arguments | 命令参数完整性需要专门表单 | 逐字段校验、必填提示、提交返回原命令 action | 复用内联字段组件；可从命令面板明确替换/返回 |

### 10.2 SideQuestion / BTW dock spec

- **入口与聚焦**：`/btw`、Commands、后续快捷入口打开/聚焦右侧 dock；若此前有该 session 的侧问线程则恢复显示；空问题只聚焦输入，带问题立即发起（保持现有行为）。
- **并行性**：dock 显示期间主 chat 与 composer 保持可见、可点击聚焦；dock 失焦时键盘输入回到 composer，不丢 BTW 草稿；`Tab`/点击在 composer 与 dock 之间切换。
- **状态归属**：turns/loading/pending/question 状态按 session 存在 model/store；取消/关闭/切换会话/窄屏 fallback 后恢复；迟到结果按 session/requestID 丢弃（沿用现有 `btwInflight` 语义）；不写主 transcript/queue/steer 路径。
- **操作与反馈**：Ask（Enter，加载时禁重复提交/显示 spinner）、Cancel（处理中取消，`ctrl+c` 先取消/关闭而非弹 Quit）、Insert to composer（不直接发送）、Copy、Reset topic、错误内联（不可用/超时/取消文案沿用）。输入框支持粘贴/长问题/历史滚动；鼠标支持输入聚焦、滚动、按钮与复制。
- **布局与窄屏**：宽度在舒适范围（例如约 36–44 列）内自适应，有限最小高度；聊天/composer 不被挤压到不可用；低于阈值退化为全屏抽屉/覆盖层，带清晰返回按钮/Esc，恢复原 dock/composer 焦点。多个 dock 面板并存时用 tab/堆叠规则避免互相覆盖。
- **安全互斥**：阻塞 Permissions 仍以模态展示（队列用 badge）；Quit 不得悄悄压在 BTW 之上，需显式确认；`ctrl+c` 在 BTW 聚焦时只作用于 BTW 的取消/关闭语义。

### 10.3 Jobs / Agents dock spec

- **统一面板**：侧边/dock 内分为 Jobs 与 Agents（或 tab）；列表行复用 sidebar 行的状态图标、标签/描述/耗时/进度与 hover 高亮；选中行/详情同屏（宽屏列表+详情或展开行，窄屏下钻返回）。
- **Jobs**：点击行打开实时输出详情（复用 `JobOutput` 的 live 加载/刷新/错误状态）；终止/清理由明确动作触发，破坏性操作仍需确认；离开详情不丢列表状态；多个 job 不再先弹 `Picker`，直接从 dock 列表选择，命令面板路径仍可直达/过滤。
- **Agents**：点击子 agent 行打开 `SubagentTranscript` 详情，保留 Refresh、Interrupt、错误内联、不可用/无子 agent 的诚实警告与能力门控；紧贴详情提供内联 prompt composer（替换原嵌套 `SubagentPrompt`），保留发送中禁用、成功提示并刷新 transcript、失败保留草稿与内联错误、10s 超时语义；可选投递模式（普通/steer）清晰标注。
- **并行与焦点**：入口打开 dock 后，主 composer 仍可失焦后用；Esc 从内联 prompt/详情返回列表再退出 dock；行操作/刷新/中断与键盘/鼠标等价。
- **窄屏**：抽屉/全屏覆盖，返回栈保留列表位置与详情滚动；Jobs/Agents 空状态与不可用状态不占位、不清空已有 chat。

### 10.4 Message actions / 行操作 spec

- **触发**：右击 transcript block 在指针处打开；chat 键盘焦点用 Actions 键在 block 附近打开；行操作从行锚点触发；不改变 block 选中/焦点语义（沿用现有右击不选中行为）。
- **非模态 popover**：锚定并 clamp 在屏幕内；仅菜单矩形消费鼠标，外部点击直接关闭且不把点击当作模态确认；滚动/窗口变化时 clamp 更新或关闭；不得吞掉整屏下层交互；打开时保留文本/状态快照（Copy/Copy to prompt/Maximize/Fork/Rewind 使用快照，Expand/Collapse 按 ID 重读）。
- **键盘**：上下/j/k/Shift+Tab 选择、Enter/Space 激活、Esc 关闭；焦点关闭后回到原 block/行；菜单项与快捷键提示（帮助层）同步。
- **动作与安全**：Copy、Copy to prompt（写入 composer 并聚焦，保留分隔换行）、Maximize（打开 MaximizedBlock lightbox）、Toggle expand、Preview image、Fork here、Rewind here（先关闭 popover，再进入 RewindConfirm 模态）；Copy 操作不意外移动焦点（沿用现有语义）。行操作（Goal 暂停/恢复/完成/清除、队列 steer/edit/remove/clear、子 agent 打开/prompt/interrupt）共享同一 popover 机制；有副作用的操作给出 status/notice 反馈与错误恢复。

### 10.5 快速控件 spec（Models / Effort / PermissionMode / Notifications / Theme）

- 锚定到触发入口（模型徽标/状态栏/标题栏或对应行），屏幕边缘 clamp；弹出时保留当前上下文，不遮住 composer，不产生整屏 opaque 层。
- 列表为单选：当前值明确标记；支持上下/点击、Enter 应用、Esc 取消、必要的输入过滤；鼠标 hover/点击与键盘一致；列表超长时滚动。
- `Models` / `Reasoning Effort` 保留 session 前置条件（未创建 session 时先创建再重开）、不可用 capability 的诚实警告、选择后刷新 busy 状态并 toast/status 报告；记住 per-agent 值时不静默使用不可用值（与现有 ACP 约束一致）。
- `PermissionMode` 保留普通/YOLO/Sysadmin 或 sideband preset 的选项集合与 `alt+y`/`shift+tab` 快捷路径一致，选择后立即反馈模式变化。
- `Notifications` 保留 auto/native/osc/bell/disabled 选项、原生支持探测与配置持久化；`Theme` 快速切换保留实时预览与 Esc 还原（不得留下错误预览）；复杂管理/编辑入口通往设置场景而非再开模态。

### 10.6 Settings / Sessions scene spec

- **场景入口**：全屏设置场景从 Commands/菜单进入，替换主工作区；顶部/侧边分区导航：MCP、Themes、Notifications、Sessions（MCP/主题/通知/会话管理），保留返回 chat 的固定键与按键帮助；Esc 逐级返回并在有未保存修改时内联确认（不弹第二层模态）。
- **通用行为**：搜索/过滤、列表-详情、键盘与鼠标一致；保存/取消语义明确（即时保存项显示配置写入结果，表单项有显式保存与脏状态保护）；写入失败在场景内展示并允许重试；异步加载/空/错误状态明确。
- **MCPConfig**：保留 server 列表、增删改草稿、transport 能力警告（stdio/http/sse、缺失字段、未知 transport）、“new sessions only” 通知；字段编辑可锚定 popover/内联验证，确认删除走场景内联/popover 确认。
- **Theme management / ThemeEditor / ThemeNew**：场景中完成主题列表、预览（Esc/返回还原）、重命名/删除（行内模式，必要时确认）、编辑槽位（保留保存/还原）与新建（内联命名字段，继承当前 base）；状态迁到 model，避免嵌套 Theme→ThemeNew/ThemeEditor。
- **Notifications settings**：复用快速控件的选项与持久化；显示当前值与探测到的能力。
- **Sessions management（Hybrid）**：搜索/恢复、重命名（行内）、删除（显式确认）、元数据展示；保留轻量快速切换入口（popover/drawer 或命令面板）服务日常高频切换；旧 `ctrl+s`/命令入口语义兼容。
- **长 Info 详情（可选）**：token/session status/错误长文本可在此类详情面板或 dock 中展开，短摘要仍走 status/notice。

### 10.7 反馈与队列 spec（Info / 权限）

- `Info` 的短状态、token 摘要、错误摘要走 status/notice：info 短 TTL、warn 较长、error 最长；错误/警告可点击展开（复用 `clickStatusNotice` 与 `Status.Show` 的序列号清除语义，避免旧 TTL 清掉新消息）。
- 权限请求等待多个时显示持久 badge/pill（数量、工具名/超时提示），不覆盖当前模态/表单；当前 Permissions 模态关闭后不偷偷在其他模态上 push 下一个，而是等待用户稳定/进入队列或显式处理。
- 通知/队列状态在 session 切换、解决、超时时正确清理；错误详情不再作为独立并列模态阻挡主流程。

## 11. 事实 / 推断边界与审计说明

- **事实 [F]**：本文第 2、3、5 节及第 7 节中的文件/函数/行号、Dialog 栈行为、按键与鼠标路由、布局槽位、状态字段、动作衔接均来自基线 `64836e089` 的静态阅读；未运行性能采样、未收集真实用户遥测。
- **推断 [I]**：第 1 节结论中的优先级判断、第 3 节的频率/重要性、所有 Keep/Move/Hybrid 决策、目标规则、切片划分与风险估计都属于审计建议，可能随用户测试与实现反馈调整。窄屏阈值、dock 宽度等需实现时用终端测试标定。
- **实施状态**：当前没有实现任何目标改造；旧 Dialog、ID、action 与快捷键仍是唯一工作路径。请在实现每个切片时同步更新本文的“已完成/偏差”状态，而不是把计划误读为现状。
- **在途工作边界**：本文不假设其他未合并分支/在途功能已落地，也不对其状态做断言；`ACP_OPTIMIZATION_ROADMAP.md` 中的在途条目仅作为协调背景。若后续实现触及同一热点文件（尤其是 `internal/ui/model/ui.go` 与 `internal/ui/mouse`），应按 roadmap 的 Ownership/Verification 约定串行集成。
- **文档交付验证**：本次只改 `docs/ACP_UI_INTERACTION_AUDIT.md` 与 `docs/ACP_OPTIMIZATION_ROADMAP.md` 的引用条目；提交前运行 `git diff --check`，语义提交 `docs(ui): audit modal dialog usage and interaction surfaces`。
