# Studio 桌面界面设计规范

## 1. 布局与密度（原生桌面优先）
- 保持 macOS 原生专业桌面工具的高信息密度与紧凑秩序，不照搬营销落地页式 1.5× 放大留白。
- 卡片、浅凹槽（`Sunken`）与细分割线按信息分组克制使用，靠紧凑留白、对齐和三级明度区分层级。
- 统一卡片布局原语（`studio/internal/pages/card_layout.go`）：采用画布外置分组标题 + 单张 `Surface` 分组卡（`groupedSection`）、独立暗红边框 `dangerSection` 危险操作区、顶部三栏 `kpiStrip` 概览条、单一全宽多列表格卡（报告列表）、三段紧凑模型卡、全宽横向对比推荐行（左信息 + 竖线 + 右对齐等宽指标列），以及置于卡片外画布层的页面级下划线模式 Tab。
- 界面不平铺防御性免责声明或底层实现解释；状态、单位与操作入口直接、清晰呈现。

## 2. 视觉、色彩与表面层级
- 保留 5 套低饱和专业主题色板（工程钴蓝默认、深曜靛蓝、石墨松石、暖纸陶土、克制黑白），支持浅色 / 深色 / 跟随系统。
- 保持 `Canvas → Sunken → Surface → Elevated` 表面层次、克制的微阴影（`Elevation.XS`）与清晰的三级文字灰（`FgPrimary` / `FgSecondary` / `FgTertiary`）。
- 禁止装饰性彩色渐变、高饱和霓虹色与厚重投影（按钮触感键帽允许克制的微明度高光与底缘落差）。

## 3. 字体、字阶与可调字号
- **字体**：全局内置并使用 **Geist** 静态字体（400 / 500 / 600 / 700），数值统一开启 `tnum` 等宽数字特性。
- **字阶体系**：采用比例 `Rem` 字阶（`PageTitle 1.57rem`、`MetricLarge 1.71rem`、`Metric 1.29rem`、`HeaderTitle / CardTitle 1.14rem`、`Section / Body 1.0rem`、`Caption ~0.96rem`、`ShellLabel 0.75rem`、`ShellDetail 0.68rem`）；顶部内容标题栏使用 `HeaderTitle`（`600` 半粗）与 48px 窗口顶栏高度匹配，小标签紧凑衬托核心指标。
- **五档字号设置**：「设置 → 外观 → 字号」提供 **更小 / 小 / 默认 / 大 / 更大** 五档等距缩放；其中「默认」对齐 `t.FontSize × 0.96`（macOS 为 `12.48px`），「更大」对应 `14.0px`。

## 4. 栅格、控件与图标
- **格式塔 4px 间距体系与控件**：以 `4px` 为严格整数步长（`studio/internal/design/spacing.go` 统一定义 `SpaceTokens`，全仓间距零非 4px 字面量），按格式塔原则分为 **接近性关系层（`Space.Rel.*`）** 与 **共同区域嵌套内边距层（`Space.Inset.*`）**：接近性严格递增（`Atomic = 4px` 不可分单元内部、`Tight = 8px` 同组相邻项、`Group = 12px` 容器内子块/卡片栅格、`Section = 16px` 独立功能分区、`Chapter = 24px` 主结构分隔）；嵌套内边距随层级递减且满足外包内不倒挂（`Page = 24px` → `Surface = 16px` 统一主表面/卡片/弹窗/抽屉内边距 → `NestedX = 12px / NestedY = 8px` 浅凹槽与列表行 → `ControlLargeX = 16px / ControlX = 12px / ControlCompact = 8px / ControlY = 4px` 控件 → `MicroX = 8px / MicroY = 4px` 徽标胶囊，空状态垂直留白 `Empty = 32px`）。标准控件高度采用 `Control` 标尺（`Control.XS = 24px`、`SM = 28px`、`MD = 32px`、`LG = 36px`），同心圆角按层级紧凑收敛（`4px–16px`，其中控件 `8px`、卡片 `12px`、弹窗 `16px`）。
- **图标**：统一使用 **Kubai Icons** Line 风格线性图标库（`https://icons.kubai.design/`，24×24 网格、2px 圆端描边），按桌面控件语境采用紧凑尺寸（常规按钮与行内图标 `14–16px`），避免大图标压过正文。
- **点阵状态与加载指示（Dots Engine）**：异步加载、运行中活动（测评/长上下文测速/最佳配置/下载进度/资源等待采样）、远端机器配对与探测/升级、应用更新多阶段流转、服务过渡与连通性探测等活跃态反馈统一使用基于 `studio/internal/dots` 与 `studio/internal/design/dots_matrix.go` 的原生点阵组件（`dotMatrix` / `dotLoader` / `dotStatusMorph` / `dotProgressMorph` / `dotProgressRing` 以及 `badgeOptions{Live: true}`），按语境选用克制尺寸（按钮与活跃徽标 `12–14px`、列表/卡片/弹窗/Toast `14–20px`）与主题语义色，静态/历史/稳态保持静止点阵零动画开销，并在「减少动效」下静帧展示、在「高对比度」下增强底点并收敛光晕。
- **按钮表面与工具按钮**：常规按钮按强到弱分为五档中性灰触感键帽变体（`ButtonPrimary` 近黑板岩 `#404859 → #273042`、`ButtonSecondary` 白色键帽 `#FFFFFF → #F4F5F7`、`ButtonOutline` 柔和浅灰三级键帽 `#F3F4F6 → #E7E9EC`、`ButtonGhost` 悬停微灰/按压凹槽、`ButtonLink` 细下划线配悬停右移箭头），在 `studio/internal/design/button_tokens.go` 与 `studio/internal/design/button_material.go` 统一以五层材质 Token（180° 顶光微渐变、1px 边框、2 层内阴影置前于 2 层外投影并按态补零平滑过渡，投影按 `u = Height / 56` 克制收敛）驱动；按钮尺寸对齐桌面 `Control` 栅格并随五档字号与系统 `TextScale` 联动——常规 `MD` 全站统一高度 `28px`（`Control.SM`、`Caption` 字号、圆角 `6px`、水平内边距 `12px / 8px`、图标 `14px`，覆盖顶栏主 CTA、页面/卡片/表单/弹窗按钮、受管服务卡片底栏 `tactileLabeledButton` 与方形工具图标按钮）、行内微操 `SM` 高度 `24px`（`Control.XS`、`0.92rem` 字号、圆角 `6px`、水平内边距 `8px / 8px`、图标 `13px`，用于分区标题行与行内快捷操作）、大号 `LG` 高度 `32px`（`Control.MD`、`Body` 字号、圆角 `8px`、水平内边距 `16px / 12px`、图标 `14px`），字重统一 `600`，动效时长由 `studio/internal/design/motion_layout.go` 统一提供（位移 120ms、阴影 140ms、颜色 160ms）。轻量红框危险（Quiet Danger）、实心危险与工具栏方形按钮复用同一套材质与尺寸引擎；全站纯图标操作按钮（顶栏、工具栏、表格行、模型与服务卡片及诊断复制）默认采用 `28×28`（`Control.SM`）配悬停 Tooltip 与完整无障碍标签；与 `Control.MD`（`32px`）搜索/下拉筛选控件同行的工具栏按钮与纯图标按钮可采用 `LG`（`32px` / `32×32`、圆角 `8px`、`AlignSelf(Center)`）以与同行输入控件齐平。
- **按钮摆放层级**：
  - 页面级标题、机器/状态徽标与工具/新增按钮统一置于顶部内容标题栏（`ContentTitle`，与侧栏返回/折叠按钮同行对齐）；卡片或折叠区块的辅助按钮（刷新、复制、探测、收起）置于对应标题行右侧，不另起独立按钮行。
  - 表单、抽屉、弹窗底栏统一左次要/关闭、右主操作（右对齐）；破坏性清理动作集中放置于页面底部的独立红色 `危险操作` 区块（`dangerSection`），与常规保存控件物理隔离。

## 5. 壳层导航、页面交互与低噪状态
- 壳层双工作区切换（推理 ⇄ 测评）、顶栏与侧栏统一返回、测评图导出与图表、社区推送、推荐/已安装模型与引擎筛选细则、顶部环境准备条及三级报错诊断规范已按主题拆分至 [studio/DESIGN_SHELL.md](studio/DESIGN_SHELL.md)。

## 6. 入场与切换动效
- **统一 Token 与入场原语**：所有时长、曲线与弹簧 Token 集中在 `studio/internal/design/motion_layout.go`，入场与退场转场逻辑集中在 `studio/internal/design/motion_entrance.go`；组件只读 Token，不在页面里散写毫秒数。
- **从触发处出现**：弹层、下拉与侧弹面板以触发器一侧为原点，沿展开方向轻微压扁并回弹（面积越大回弹越小）；Tooltip 只位移不回弹；点击内容打开的预览从点击点展开。
- **容器先行、内容随后**：表面先入场，内容延后约 25ms 滑入；列表首屏逐项上浮（最多前 8 项错开），新增项先撑开高度再淡入。
- **周边联动**：对话框、预览与抽屉打开时主内容区后退（缩小并轻微模糊）；折叠区、列表与通知堆叠的让位与主体同曲线。抽屉、整页与 Tab 切换不回弹。
- **离场更短**：离场约 150ms、ease-in、无回弹，并从当前状态中断，不回到起点。
- **减少动效**：系统开启「减少动效」时只保留淡入淡出，布局变化立即完成。

## 7. 渲染验收
- 以 Go 无头 `ui.NewTester`（覆盖各字号、主题与交互状态）和真实 Studio 原生窗口（`mise run dev` 与 `ReleaseUITests` 自动化截图）为准，核验对齐、换行、对比度与无遮挡表现。
