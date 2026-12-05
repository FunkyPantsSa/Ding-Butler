# 可配置告警规则开发设计

> 状态：一期已落地，实施范围、代码拆分与待现场验收项见 [实施记录](custom-alert-rules-implementation.md)；本文保留设计与后续路线。\
> 适用范围：Ding-Butler 的 Analyzer 检测事件、BFF 告警研判、区域标定、事件与通知链路、Web 告警配置界面\
> 目标读者：产品、前后端开发、测试与运维

## 1. 概要与设计结论

当前系统已经把**视觉/音频感知**和**业务告警**放在不同服务中：Analyzer 产生检测事件，BFF 消费这些事件并执行规则，命中后创建业务事件、通知 Outbox、快照/事件视频任务并通过 SSE 推送。当前主要限制是 BFF 的规则定义和条件写在 `rules.Engine` 的固定分支中，前端告警页也用固定清单呈现。页面能开关规则、调级别/冷却和少数阈值，不能把已有检测能力自由组合成新场景。

建议保留现有检测器和告警事件管道，将固定规则改造成一个**受约束、可版本化、可解释的声明式规则系统**。用户通过表单选择能力、对象、区域、事件关系、时间条件和告警动作；后端校验后运行结构化定义，不执行任意脚本或表达式。现有规则迁移为内置模板，继续作为可编辑或可复制的起点。

一期应优先解决用户已经明确提出的完整闭环：

1. 在底图上绘制并保存有稳定 ID 的区域。
2. 目标类型可以按“宠物—猫/狗”继续筛选。
3. 目标经防抖确认进入区域时产生一次进入事件。
4. 目标经确认离开区域时产生一次离开事件，并附带本次停留时间。
5. 可设置在区域内连续停留达到指定时长时告警。
6. 用户能看到规则为何可用、为何暂不可用，以及每条事件具体由哪条规则、哪些观测触发。

本设计不扩大模型本身的识别类别。规则只能组合已经产生且可用的检测能力；新物体类别、新的身份识别或声音定位仍需相应的模型/感知能力。

## 2. 当前实现与改造边界

### 2.1 当前事件流

当前主链路为：

```mermaid
flowchart LR
    A[摄像头画面/音轨] --> B[Analyzer 解码、检测、跟踪]
    B --> C[Redis detection.events]
    C --> D[BFF Consumer]
    D --> E[固定 rules.Engine]
    E -->|命中| F[business_events + notification_outbox + event_clip_jobs]
    F --> G[SSE、通知、快照及事件视频]
```

Analyzer 检测事件当前包含 `event_id`、`session_id`、`stream_id`、`type`、`confidence`、归一化 `bbox`、会话内 `track_id`、`wall_time_ms`、`calibration_version`、`model_version` 和 `payload`。BFF 会先应用全局置信度阈值，再拒绝过期标定版本的事件，保存原始检测记录并调用规则引擎。规则命中后，现有业务事件写库、通知 Outbox 和事件剪辑任务有既有的可靠处理路径，应在改造中复用。

### 2.2 当前可组合的感知能力

当前能力目录至少应覆盖以下类型，并在运行时区分“编译/配置支持”和“本实例当前可用”：

| 能力 | 当前来源及输出 | 空间/跟踪信息 | 备注 |
| --- | --- | --- | --- |
| 人员 | YOLO 目标检测，事件 `PERSON` | 有 bbox、会话内 track ID | 人员移动等属性来自 payload |
| 猫、狗 | YOLO 的 cat/dog 类别，后端事件统一为 `PET`，payload 携带 `species=cat/dog` | 有 bbox、会话内 track ID | 当前规则常把猫狗合并处理；没有个体身份识别 |
| 人体姿态/动作 | `POSE` 属性及姿态状态，ST-GCN 可选复核 | 有人员 bbox、track ID | 可输出站/坐/躺、跌倒候选、躺卧/静止时间等信号 |
| 火焰、烟雾 | 可选火烟模型，事件 `FIRE` / `SMOKE` | 有 bbox | 当前通过模型检测窗口和命中数抑制瞬时误报 |
| 音频事件 | 可选 YAMNet 与类别表，事件包括 `CRY`、`SCREAM`、`AUDIO_ALARM`、`GLASS_BREAK`、`PET_VOCAL` | 当前没有 bbox 或音源坐标 | 音频类别不能直接使用视觉区域条件，除非另行提供麦克风区域或声源定位能力 |

不同检测器是否可用取决于模型文件、服务配置、音轨、ffmpeg 和会话是否实际加载成功。规则编辑页不能仅根据“代码支持某类型”就显示为已运行，必须读取运行时能力状态。

**契约核对项：** 当前检测流水线会产生 `POSE`，但 `api/schema/detection_event.json` 的 `type` 枚举应核对并补齐该值；迁移时以实际 Analyzer/BFF 事件类型为准，统一 Protobuf、JSON Schema、OpenAPI、前后端类型和测试夹具。

### 2.3 当前区域及规则限制

- 区域标定保存归一化多边形；目前多边形按区域类型 key 分组，单个区域包含名称和顶点。
- 内置类型包括休息区、危险区、宠物禁区、卫生间、卧室和大门。前端允许添加自定义类型，但类型清单/显示名称目前保存在浏览器 `localStorage`；新增类型不会自动获得告警逻辑。
- 后端 `inNamedZone` 只检查写死的区域 key，并以检测框中心点是否落在多边形内作为命中条件。
- `cat_zone` 会在任一 `PET` 位于宠物禁区或危险区时产生候选；不会比较前后帧的区域状态，因此不是严格的“刚进入”事件。猫和狗目前共用该规则。
- `zone_dwell` 只用于人员在卫生间区域的滚动窗口命中计数，默认 20 分钟内 60 次；不是连续驻留计时。
- 当前冷却 key 以规则和摄像头为主要粒度，同一路摄像头的不同目标可能相互压制。
- 跟踪器使用 IoU/中心距离进行轻量关联，track ID 只在 Analyzer 会话中有效；它不是跨重启的宠物身份。
- 当前告警配置放在 `settings` 的 `alert_rules` JSON 中；前端规则字段在代码里静态声明。

因此改造应聚焦在规则定义、区域引用、状态型条件、规则解释与配置体验，不必重写已有模型推理链路。

## 3. 目标、非目标与设计原则

### 3.1 目标

1. 允许在已安装且已启用的检测能力上创建、编辑、停用、复制和归档用户规则。
2. 支持对象类别/属性、摄像头范围、区域、空间事件、姿态/音频等类型化条件。
3. 支持即时检测、区域进入、区域离开、区域驻留超时、滚动窗口命中和模式/时段筛选。
4. 支持对入区/出区进行连续命中确认、遮挡宽限和目标丢失处理，防止边界抖动制造重复事件。
5. 保留现有通知、快照、事件视频、SSE、确认/误报和 Outbox 能力。
6. 为告警存储触发规则版本及必要证据，令详情可解释、可审计。
7. 兼容现有配置、事件、区域标定和调用现有接口的客户端。

### 3.2 非目标

- 通过规则配置创造检测模型没有提供的新物体类别或高层语义。
- 在一期实现任意脚本、用户代码、正则式脚本执行或无上限的通用工作流引擎。
- 识别同一只猫跨摄像头、跨会话或长时间重启前后的真实身份。
- 仅根据画面“没有检测到目标”就断言目标已通过某条边界离开。
- 将无空间信息的音频事件伪装成具有 bbox 的区域检测。
- 让规则配置承担摄像头接入、模型训练、PTZ 规划或录像策略管理。

### 3.3 设计原则

- **能力与规则分离：** Analyzer 输出观测事实；BFF 将观测转成标准领域事件并评估规则。
- **有限且可验证：** 条件使用白名单类型、运算符和范围，不执行代码。
- **默认可解释：** 每个新告警都能追溯到规则 ID/版本、目标、区域、时间及观测证据。
- **状态边界明确：** 区域状态以摄像头、分析会话、目标 track 和区域为作用域；不把临时 track ID 当永久身份。
- **按可靠事件交付：** 状态转换应幂等；崩溃恢复不能悄悄吞掉已确认的进入/离开事件。
- **向后兼容：** 旧规则和旧业务事件继续可读，逐步迁移而不是要求用户重建设置。

## 4. 用户需求与验收场景

### 4.1 猫进入、离开并计时

设置：对象类别“宠物”，物种“猫”，区域“阳台”；进入确认 2 次，离开确认 2 次，短暂遮挡宽限 2 秒。

预期行为：

1. 阳台外的猫第一次被检测到多边形内时，进入待确认状态，不立刻告警。
2. 随后的确认观测仍在阳台内，确定一次区域进入；生成“猫咪进入阳台”业务事件。
3. 进入时间记为该组连续确认观测的第一帧时间，防止确认延迟人为增加入区时间。
4. 若设置了驻留超时，达到阈值后该次区域访问最多触发一次超时告警；如果配置了重复提醒，按规则间隔重复。
5. 目标在遮挡宽限内重新被检测且仍在区内，则延续同一次访问；不重新触发进入。
6. 连续确认目标位于区域外时，确定一次离开；生成离开事件，附本次观测停留时长。
7. 目标直接消失或摄像头断流时，不冒充“已观察到离开”；按丢失策略标记访问不完整，并避免发送错误的离开提醒。

### 4.2 其他可组合场景

- 无人值守模式下，人员进入“大门区域”即告警。
- 夜间时段，人员离开“卧室区域”后进入走廊区域时告警。
- 人员在卫生间连续停留超过设置时长时告警；门口区域内人员短暂经过不算驻留。
- 猫进入“猫砂盆区域”时记录事件，离开时记录一次使用时长（仅在目标连续跟踪有效期间）。
- 火焰或烟雾检测在短窗口达到命中条件后告警；音频尖叫达到连续/计数条件后告警。
- 人体“躺卧”且位于非休息区持续一段时间后，产生与现有久卧规则相同的业务告警。

上述场景中，音频事件如要限定区域，需要一个明确的声音来源范围能力。现有 YAMNet 分类事件没有空间坐标，不能选择任意画面多边形作为其来源位置。

## 5. 建议的领域模型

### 5.1 术语

| 名称 | 含义 |
| --- | --- |
| Capability（能力） | 识别器能够提供的事件类型及属性声明，如 `PET.species`、`PERSON`、`FIRE` |
| Observation（观测） | Analyzer 在单个采样时刻提供的检测事实，包含置信度、bbox、track 和 payload |
| Entity（目标） | 在一个分析会话内由 track ID 关联的一组观测；不代表现实世界永久身份 |
| Zone（区域） | 归属于摄像头、具有稳定 ID、名称、类型和归一化多边形的空间范围 |
| Domain Event（领域事件） | 规则引擎从观测/状态中产生的语义事件，例如 `zone.entered`、`zone.exited`、`zone.dwell_threshold` |
| Rule（规则） | 由能力筛选器、条件、时间语义、作用域和告警动作组成的版本化定义 |
| Business Event（业务告警） | 匹配规则后写入现有事件列表、SSE、通知和媒体链路的持久记录 |
| Visit/Episode（区域访问） | 某个目标从确认进入到确认离开或跟踪失效之间的一次区域状态周期 |

### 5.2 能力注册表

规则编辑器不应把 `AlertsView.vue` 中静态的规则列表当作唯一能力来源。BFF 应提供类型化能力目录，来源可以由静态契约 + Analyzer 运行时状态组成。每个能力至少描述：

- 稳定 `capability_id`、展示名称、数据类型和分类（视觉对象、姿态、火烟、音频）。
- 当前事件类型、事件 payload 属性、属性值枚举和置信度语义。
- 是否携带 bbox、track ID、时间戳、空间定位或连续跟踪状态。
- 支持的运算符，如类别相等、数值比较、存在/不存在、区域关系、时间窗口。
- 运行状态：`available`、`disabled`、`model_missing`、`source_unavailable`、`unsupported`。
- 对应的模型/数据源说明和不可用原因（不得输出凭据或内部敏感信息）。

目录返回“当前可配置项”和“当前实例实际可运行状态”。用户可保存暂不可用的规则，但页面必须标记其暂停原因；不能让用户以为规则已生效。

一期类别最少覆盖 `PERSON`、`PET` 加 `species=cat|dog`、`POSE` 属性、`FIRE`、`SMOKE`、`CRY`、`SCREAM`、`AUDIO_ALARM`、`GLASS_BREAK` 和 `PET_VOCAL`。新增感知能力时应先扩展目录和事件契约，再暴露给编辑器。

### 5.3 Zone 区域模型

建议让每个区域对象拥有跨标定版本稳定的 `zone_id`，并保留归一化坐标：

```json
{
  "id": "zone_01J...",
  "name": "阳台",
  "type": "custom",
  "points": [[0.12, 0.18], [0.73, 0.18], [0.70, 0.92], [0.15, 0.88]],
  "enabled": true
}
```

当前标定数据可按区域 key 分组，形如 `polygons[zone_type] = [{name, points}]`。迁移需同时支持读取旧格式；首次保存时为旧区域生成稳定 ID，后续修改多边形时沿用 ID。自定义区域类型及名称要从 `localStorage` 迁入服务端持久配置或改为区域自身的服务器端字段，否则换浏览器、清理浏览器数据或多用户时类型定义会丢失/不一致。

规则建议引用 `(stream_id, zone_id)`，而不依赖用户可编辑的名称或区域类型字符串。名称用于显示，`zone_id` 用于关联。若删除被启用规则引用的区域，应阻止删除或先要求用户停用/重新绑定相关规则；不允许悄悄把规则重新指向同名新区域。

区域属于具体摄像头和当前摄像头视角/预置位。已有 PTZ 逻辑会使标定过期；标定处于 stale 时，依赖该区域的规则必须标记暂停，不应使用旧多边形产生新告警。标定版本更新但 ID 保持不变时，可继续使用该区域；更新完成后清除旧状态基线，之后首次可见观测只建立基线，避免“保存标定”本身制造进入事件。

一期边界判断可以继续采用 bbox 中心点。数据模型可预留 `anchor`（`center`、`bottom_center`）和 `overlap_ratio`，但不应在没有 UI/测试支持前暴露未实现选项。不同物体类别可能需要不同锚点；人类的底边中心与宠物 bbox 中心效果不同，未来可以由能力目录声明推荐锚点。

### 5.4 规则对象与声明式定义

规则至少包含：

| 字段组 | 说明 |
| --- | --- |
| 身份 | `id`、`name`、可选描述、创建/修改时间、版本号 |
| 状态 | `enabled`、规则运行状态及验证错误 |
| 作用范围 | 全局默认、选定摄像头或摄像头组；一期至少支持选定摄像头 |
| 触发器 | 检测事件、区域进入/离开/驻留、时间窗口命中等类型化事件 |
| 筛选条件 | 对象类别/物种、姿态、模式、摄像头、区域等 |
| 时间条件 | 连续确认次数/时长、窗口和最少命中数、驻留阈值、遮挡宽限 |
| 动作 | 事件名称/类型、级别、通知渠道继承或子集、冷却/重复策略 |
| 来源 | 内置模板 key、规则定义 schema 版本及审计记录 |

规则定义以 JSON 存储是可行的，但必须先解码成强类型结构并执行严格验证。拒绝未知字段、未知 capability、未授权摄像头、非法 zone ID、未支持的操作符、NaN/Infinity、负数和超范围时间参数。不得用 `eval` 或解释任意用户脚本。

下面是用于说明语义的**建议结构示例**，不是已发布 API 契约：

```json
{
  "schema_version": 1,
  "name": "猫咪进入阳台",
  "enabled": true,
  "scope": { "stream_ids": ["cam1"] },
  "when": {
    "event": "zone.entered",
    "entity": { "capability": "PET", "attributes": { "species": "cat" } },
    "zone_id": "zone_balcony",
    "confirmation": {
      "inside_hits": 2,
      "outside_hits": 2,
      "lost_grace_ms": 2000
    }
  },
  "then": {
    "event_type": "zone_enter",
    "severity": "medium",
    "channels": "inherit",
    "deduplication": "once_per_visit",
    "cooldown_seconds": 0
  }
}
```

离开规则使用 `zone.exited`，并可声明在事件证据中附带该 visit 的 `observed_duration_ms`。驻留规则使用 `zone.dwell_threshold` 与 `duration_ms`，每次访问默认只触发一次；如需要反复提醒，应显式设置 `repeat_every_seconds`。对用户显示的摘要由服务端根据结构化定义生成，避免 UI 显示与运行条件不一致。

## 6. 规则条件及其语义

### 6.1 一期建议支持的触发类型

| 触发器 | 意义 | 需要的数据 |
| --- | --- | --- |
| `detection.match` | 某类检测达到有效置信度 | 能力类型、属性、置信度 |
| `zone.entered` | 同一实体由区外转为区内，且过进入防抖确认 | 带 bbox/track 的实体、zone、状态 |
| `zone.exited` | 同一实体由区内转为区外，且过离开防抖确认 | 带 bbox/track 的实体、zone、状态 |
| `zone.dwell_threshold` | 本次 visit 的区内观测时长达到阈值 | `zone.entered_at`、最近有效观测 |
| `window.count_reached` | 滚动窗口内不同有效观测达到最少数 | 事件类型、窗口、去重事件 ID |
| `attribute.threshold` | 姿态/动作数值等属性满足阈值 | payload 属性和类型化比较运算符 |

### 6.2 条件组合

一期采用有限、可解释的条件集合。建议先支持单个触发器与若干 `AND` 筛选条件，例如“猫 + 阳台进入”“无人值守 + 人员 + 大门区域进入”“火焰 + 6 秒内命中至少 2 次”。需要“或”逻辑时，用户可先建立两条规则；之后再提供有边界的 `any` 条件组。复杂跨规则引用、无界事件序列和任意表达式留待后续版本。

时段和模式过滤应具有明确时区语义。模式来自摄像头当前模式；绝对时段按服务端配置的用户时区解释，并在事件证据中保存实际计算后的时区和条件。模式变化本身不得重置目标区域状态。

### 6.3 置信度的处理

当前 Consumer 在规则运行前就用全局 `confidence_threshold` 拒绝低分事件，因此规则引擎看不到低于该门槛的观测。一期建议保留全局置信度作为最低接收门槛，规则级阈值（若暴露）只能设置为大于等于全局门槛；否则页面应提示需要先调整全局阈值。若未来需要各规则独立降低阈值，必须同步改 Analyzer 推理阈值、BFF 入站过滤和事件持久化策略，不能只在规则 JSON 增加字段。

对音频事件应用同一置信度语义前，应核实 Analyzer payload 是否稳定提供分值并受全局门槛约束。若音频/火烟使用各自不同阈值，应由 capability 声明其阈值来源，规则编辑器不能误示统一门槛。

### 6.4 停留、命中次数与冷却是不同概念

- **驻留时长**：同一实体在同一区域一个 visit 期间的计时。
- **检测窗口命中数**：多个有效检测事件在滚动窗口中的计数，必须按 `event_id` 幂等去重；不能把同一事件重试计多次。
- **确认命中数**：用于过滤单帧误检，连续 N 次落在同一状态才确认进入/离开。
- **冷却**：告警触发后抑制同一逻辑范围内重复告警的时间。
- **每次访问触发一次**：限制在单个区域 visit 中某一规则只触发一次，不等于冷却。

配置 UI 必须用不同名称和帮助文本展示这些参数，不要把“窗口内命中次数”称作“连续停留”。

## 7. 区域状态机和时间语义

### 7.1 状态作用域

目标-区域状态 key 至少包含：

```text
stream_id + session_id + track_id + zone_id
```

可附带标定版本或状态 epoch 防止视角切换后继承旧状态。不能只用 `track_id`，不同 session 会复用类似的临时 ID。状态不跨摄像头或会话合并；一期不承诺“这就是同一只猫”。

### 7.2 状态集合

建议使用 `OUTSIDE`、`PENDING_ENTER`、`INSIDE`、`PENDING_EXIT`、`UNKNOWN` 五种状态。

```mermaid
stateDiagram-v2
    [*] --> UNKNOWN
    UNKNOWN --> OUTSIDE: 首次有效观测在区域外
    UNKNOWN --> INSIDE: 首次有效观测在区域内\n只建立基线，不发进入事件
    OUTSIDE --> PENDING_ENTER: 首次有效区内观测
    PENDING_ENTER --> INSIDE: 达到进入命中/时间阈值\n发 zone.entered
    PENDING_ENTER --> OUTSIDE: 确认前回到区外
    INSIDE --> PENDING_EXIT: 首次有效区外观测
    PENDING_EXIT --> OUTSIDE: 达到离开命中/时间阈值\n发 zone.exited
    PENDING_EXIT --> INSIDE: 确认前返回区内
    INSIDE --> UNKNOWN: session/标定失效或跟踪超时
    PENDING_EXIT --> UNKNOWN: track 丢失超时\n不伪造 zone.exited
    UNKNOWN --> OUTSIDE: 下一轮基线观测在区外
    UNKNOWN --> INSIDE: 下一轮基线观测在区内\n不发伪进入事件
```

首次观测采用**基线初始化**而不是假定从区域外进入。否则每次启动分析时，已经在房间中的猫都会产生一条新的进入事件。用户若明确需要“启动时发现目标已经在区内也告警”，应作为单独可选条件，不能隐含在默认行为中。

### 7.3 命中与时刻定义

- 进入确认：连续 `inside_hits` 次有效观测在区内，观测间隔不得超过 `max_observation_gap_ms`。进入时间记为这组有效区内观测的第一条 `wall_time_ms`。
- 离开确认：连续 `outside_hits` 次有效观测在区外。离开边界只在有实际区外观测时成立；track 超时不等同于区外。
- 区域停留：记录进入确认组的第一条观测时间。离开时将 `observed_duration_ms` 计算为离开确认时间减进入时间，并同时保存起止观测信息以说明采样误差。
- 驻留触发：在实体仍被确认位于区域内且最近观测未超过 gap/grace 限制时触发。Analyzer 持续提供跟踪事件时按观测检查阈值；如要严格按阈值时刻发出，应增加受控的定时扫描器。
- 时间以 `wall_time_ms` 作为可读 UTC Unix 毫秒时间，PTS 只用于录像定位。不得以消费/处理时间代替观测时间计算停留。
- 事件应使用“检测确认的进入/离开”与“估算停留时间”等准确措辞。采样并不能证明物体在两帧之间的精确轨迹。

### 7.4 遮挡、缺帧、丢失和重置

- 小于 `lost_grace_ms` 的观测空档：保持访问状态，目标恢复且仍在区内时延续当前 visit；时间计算是否包含这段空档须固定为一种定义，并显示在规则帮助文本中。建议一期将不超过宽限的短空档计入估算时长。
- 超过宽限仍未看到目标：状态转 `UNKNOWN`，记录 `end_reason=track_lost`，不产生“离开区域”告警，不继续累计停留。重新出现时只建立基线，避免把失联期间当作仍在区内。
- Analyzer 会话重建、摄像头断流后新 session、标定版本变动、PTZ 导致标定 stale：当前区域状态转为失效/unknown。恢复分析后建立新基线，不跨无观测区间续算。
- 收到较旧或重复的观测不能回退状态。以 `event_id` 幂等并对时间顺序做防护；同一帧/同一毫秒事件应定义稳定排序，避免重复计数。
- 如果 Redis 状态存储不可用，stateful 规则不能伪装正常运行。应标记暂不可用或降级；无状态规则仍可运行。恢复后初始化基线而非补发不可信的进入/离开。

### 7.5 识别框与边界

一期使用归一化 bbox 中心点判断区域命中，与当前代码行为一致。后续经实际素材评估后可支持能力特定的锚点，例如人的 `bottom_center` 或 bbox 与多边形重叠比例。多边形在边界点的判定必须固定并加入测试，避免同一边界点在相邻帧来回切换。

## 8. 执行架构、幂等和可靠性

### 8.1 模块边界

建议在 BFF 规则域中分成以下职责：

1. `CapabilityCatalog`：声明可用事件、属性、操作符和运行时状态。
2. `ObservationMapper`：将当前 `DetectionInput` 和 payload 映射成标准化观测；保留原始 event ID 和来源类型。
3. `ZoneResolver`：读取特定摄像头的当前有效标定和稳定 zone ID，执行空间关系判断。
4. `ZoneStateProcessor`：对每个目标-区域状态进行防抖、驻留计时和状态迁移。
5. `RuleRepository` / `RuleValidator`：读取、版本化、校验并缓存规则定义。
6. `RuleEvaluator`：对检测/领域事件执行强类型条件匹配，生成带证据的 RuleMatch。
7. `AlertMaterializer`：将 RuleMatch 转成现有 BusinessEvent，并写通知、媒体归档任务和 SSE。

`DefaultEngine` 可通过适配层继续实现旧接口，避免一次性改写 Consumer 和所有现有规则测试。迁移完成后，再逐步移除固定 switch 分支。

### 8.2 状态存储选择

规则定义、规则修订、业务告警和触发证据是持久业务数据，应保存在当前 SQLite/PostgreSQL 数据库中。高频的短时目标-区域运行状态可保存在 Redis，并设置合理 TTL；key 至少按摄像头、session、track、zone 分区。Redis 管理页需将新 key 标记为 `rule_state` 类别，受控清理仅清理符合本项目命名空间的过期状态，永不允许任意 key 清理或 FLUSH。

TTL 至少覆盖遮挡宽限和合理的 session 状态维护窗口，但不能让旧 track 状态污染新 session。session 改变、标定变更和规则更新应显式使相关状态失效。驻留超时如需离线可靠触发，必须定义是否需要在 Redis TTL 外保存任务索引；不能只靠一个不可靠的本地 timer。

### 8.3 状态变化与告警的可靠交付

现有 Redis Stream 消费会重试未 ack 的检测消息，规则引擎之后再写入数据库。新增状态机不能在内存里先改变状态、随后数据库写失败，从而造成重试时状态已前进但告警丢失。

建议为确认后的 RuleMatch 设计持久、幂等的交接点：

1. 以检测 `event_id` 保证同一观测只推进一次状态。
2. 状态迁移和确认的进入/离开/驻留结果，在同一原子步骤中写入 Redis 状态并追加 `rule.matches`（或等价的持久交接流）。可使用 Redis Lua/事务实现“去重 + 状态更新 + XADD”。
3. 独立 matcher/materializer Consumer 消费该流，按稳定 transition/match ID 调用数据库事务写 BusinessEvent、通知 Outbox、事件剪辑任务；数据库已有唯一 dedup key/ID 约束可复用。
4. 只有交接流条目已持久之后，才 ack 原始 detection 消息。match Consumer 在事务成功后 ack；失败保留 pending 消息重试。
5. stateless 规则可直接产出同一格式的 RuleMatch，使后续物化逻辑统一。

这是建议的可靠性方案，实施前需核对目标 Redis（内嵌与 Redis 7）支持的 Lua/Stream 能力和部署配置。若选择 SQL 状态事务替代 Redis，应先评估每帧观测的写放大与锁争用，并证明状态与 BusinessEvent/Outbox 在事务中具有相同幂等保障。

### 8.4 幂等与去重策略

建议分别定义以下 ID：

- 观测幂等：`event_id`。
- 区域访问：由 `stream_id + session_id + track_id + zone_id + entry_event_id` 派生 `visit_id`。
- 区域边沿/驻留 match：由 `rule_id + rule_version + visit_id + transition_type (+ dwell_threshold)` 派生稳定 `match_id`。
- 业务事件：保留当前 `business_event.id`；`dedup_key` 应包含规则身份与 episode/transition ID，不能继续只用时间桶导致不同区域/目标相互压制。

冷却作用域应在规则里明确，至少可选 `rule_camera`、`rule_entity_session`、`rule_zone` 或 `once_per_visit`。默认区域进入/离开按每次 visit 发一次，不使用全摄像头共享的宠物 cooldown。只有明确选定冷却后才抑制同一逻辑范围的重复事件。

### 8.5 多规则同时命中

默认每条匹配规则各自生成业务事件，规则 ID 进入 dedup 作用域，避免两条用户规则互相吞掉。界面应提示高重叠条件可能产生重复通知；一期不自动推断“哪条规则优先”。后续可以增加规则组或合并策略。关掉某条规则只影响未来评估，不删除已经创建的业务事件及其通知历史。

## 9. 持久化、HTTP API 与兼容

### 9.1 建议存储结构

目前使用 `settings(key,value_json)` 存告警规则适合固定小配置。自定义规则需要单条 CRUD、校验、审计、软删除、版本和列表分页，建议新增迁移表，而不是把所有规则无限扩展进单一 JSON blob：

| 表 | 建议字段 | 用途 |
| --- | --- | --- |
| `alert_rules` | `id`、`name`、`enabled`、`scope_json`、`definition_json`、`schema_version`、`revision`、`builtin_key`、`created_at`、`updated_at`、`deleted_at` | 当前规则定义；builtin key 唯一，可软删除用户规则 |
| `alert_rule_revisions` | `rule_id`、`revision`、`definition_json`、`changed_at`、`change_source` | 保存规则变更历史，复现告警时读取对应版本 |
| `business_events` 可选列 | `rule_id`、`rule_version`、`trigger_evidence_json` | 让业务事件可解释并可追溯；历史行允许为空 |

具体索引、外键和唯一约束应同时适配 SQLite 与 PostgreSQL。规则列不保存渠道密钥/URL；通知渠道引用现有全局配置。规则状态暂存在 Redis 的方案需更新 Redis 分类/受控清理与运行手册。

### 9.2 API 草案

以下路径是建议设计，需要在实现时同步到 `api/openapi/bff.yaml`、`web/src/api/client.ts`、前端 API 覆盖文档和集成测试：

| 方法和路径 | 用途 |
| --- | --- |
| `GET /api/alert-capabilities` | 获取可配置能力、属性、操作符和当前运行状态 |
| `GET /api/alert-rules` | 列出内置/自定义规则、启用状态和运行状态 |
| `POST /api/alert-rules` | 校验并创建自定义规则 |
| `GET /api/alert-rules/{id}` | 获取单条规则及当前修订 |
| `PUT /api/alert-rules/{id}` | 更新定义并生成新修订；要求可选的期望 revision 防止覆盖 |
| `DELETE /api/alert-rules/{id}` | 用户规则软删除；builtin 规则转停用/恢复默认，不物理删除历史 |
| `POST /api/alert-rules/validate` | 不保存配置，仅返回字段级校验结果和摘要 |
| `POST /api/alert-rules/{id}/simulate` | 在有充分历史观测时试运行并展示预计命中/未命中原因 |

所有私有接口沿用现有登录和写请求同源校验。摄像头作用域、zone ID、规则所有者和当前会话权限必须由 BFF 校验，不能信任浏览器传来的跨摄像头引用。API 错误应提供机器可读字段路径和用户可读原因，不回显内部栈、数据库连接或凭据。

### 9.3 能力/API 示例

能力目录响应可以类似：

```json
{
  "capabilities": [
    {
      "id": "PET",
      "label": "宠物",
      "attributes": { "species": ["cat", "dog"] },
      "supports": ["detection", "track", "zone_transition", "dwell"],
      "spatial": true,
      "status": "available"
    },
    {
      "id": "SCREAM",
      "label": "呼救/尖叫声",
      "supports": ["detection", "window_count"],
      "spatial": false,
      "status": "model_missing",
      "reason": "未加载音频模型或音频源不可用"
    }
  ]
}
```

对用户规则的响应应包含规则定义、schema version、revision、服务器验证摘要及 `runtime_status`。内部调试字段如 Redis key、消费者组错误和服务凭据不能泄露给前端。

### 9.4 事件与证据契约

新增规则事件时，建议让 BusinessEvent API/SSE 可选携带：

```json
{
  "rule_id": "ar_...",
  "rule_name": "猫咪进入阳台",
  "rule_version": 3,
  "trigger_evidence": {
    "capability": "PET",
    "species": "cat",
    "track_id": "t7",
    "session_id": "s...",
    "zone_id": "zone_balcony",
    "zone_name": "阳台",
    "transition": "entered",
    "entry_wall_ms": 1790000000000,
    "observed_duration_ms": null,
    "detection_event_ids": ["de_...", "de_..."]
  }
}
```

证据应以业务解释为目的，仅保存必要字段；保留原始 detection ID 用于追溯即可，不要在通知中附带不必要的完整 payload。旧事件可以省略新增字段，前端必须兼容 null/缺省值。区域离开事件提供 `observed_duration_ms`，并在 UI 标注这是基于检测采样估算的时间。

### 9.5 历史试运行的边界

历史 `detection_events` 能提供已被持久化的正向检测事件，但不能保证保留了每一帧、未检测帧、所有低置信度候选、track 失联边界或音频原始片段。当前清理设置也会删除过期检测事件。故一期模拟只能显示“在现存观测上的预估命中”，不能宣称是完整离线回放或真实误报率。对区域过边沿的状态仿真，需要按 `wall_time_ms`/`event_id` 稳定排序并标示数据时间范围、缺失条件和模型版本。

## 10. 前端体验与可解释性

### 10.1 告警规则页面

将静态 18 条规则清单升级为规则列表和规则编辑器，同时保留批量启停常用操作。建议提供：

1. **内置模板**：现有跌倒、久卧、入侵、猫狗区域、火烟、声音等预置规则作为系统模板展示。
2. **新建自定义规则**：选择模板或从空白创建；选择目标/能力后只展示该能力可用的属性/操作符。
3. **逐步配置**：对象/信号 → 区域/模式/时段 → 确认/窗口/驻留条件 → 告警等级/渠道/冷却 → 摘要预览。
4. **人类可读摘要**：例如“当猫进入阳台，并连续 2 次确认时，发送中等级通知”。摘要应由后端校验通过的 definition 生成。
5. **可用性提示**：模型缺失、检测器关闭、区域被删、标定过期或音轨不可用时，显示暂停原因和恢复入口。
6. **触发解释**：BusinessEvent 详情列明匹配规则、确认过程、区域、观察时间与估算驻留时长。
7. **重复风险提示**：范围重叠时提示可能由多条规则各自产生告警，不暗中合并或覆盖。

表单需要键盘可操作、字段错误定位、清晰的单位与上下限、保存中/保存失败状态；不可依赖颜色作为唯一的运行状态提示。自定义类型不能只存在 `localStorage`。规则 CRUD 流程需处理 revision 冲突，提示用户刷新或合并，不应静默覆盖。

### 10.2 规则试运行和“为什么没有告警”

建议模拟输出每条观测的简短轨迹：

```text
猫 PET 命中：是（置信度 0.83）
阳台区域关系：区内
进入确认：2/2 次
模式条件：满足
结果：将产生进入告警（规则 revision 3）
```

未触发时用安全、稳定的原因枚举，例如 `rule_disabled`、`capability_unavailable`、`confidence_below_threshold`、`outside_selected_zone`、`transition_not_confirmed`、`cooldown_active`、`calibration_stale`、`no_track_geometry`、`history_incomplete`。详细计算只在管理员认证后的模拟/调试响应里提供；无需为每个生产帧持久化大量“未匹配”日志。

## 11. 迁移与版本兼容方案

### 11.1 既有规则迁移

采用幂等、可回滚的分阶段迁移：

1. 新版本先部署新表、解析器和旧格式适配器，保留 `settings.alert_rules` 原值。
2. 为每个旧 `ruleDefaults` 创建一个固定 `builtin_key` 的内置定义；已存在旧设置时将启用状态、严重级别、冷却、窗口、命中数、阈值与时长映射到对应模板。
3. 迁移只在新规则表中缺少对应 builtin 时插入；重复启动不覆盖用户已修改的规则。
4. 读取新规则失败或表暂不可用时，短期内可回退到旧规则适配器并明确记录服务端错误；不可把错误配置默认为“所有规则开启”而不告知用户。
5. 先让新前端读写新 API；旧 `/api/settings/alerts` 保留兼容期，转换到 builtin definitions，或明确标注即将弃用。兼容层不要产生两份互相漂移的规则真相。
6. 新旧规则并跑期间必须防止相同事件重复物化。以稳定 builtin key/transition dedup ID 协调，不可仅靠事件文案去重。
7. 通过版本发布和回滚演练后，旧设置只读保留一到两个发布周期，再决定是否清理。

### 11.2 业务事件兼容

- 不改写或删除已有 `business_events`、通知 Outbox、媒体引用和事件视频。
- 历史告警 `rule_id`、`rule_version`、证据字段为空是合法状态；详情页显示“历史事件未记录规则版本”。
- 原事件 `event_type` 和 `status` 继续支持，以免筛选、日报、通知和外部调用方失效。
- 事件详情/SSE 新字段均为可选；先扩展 Schema，再更新后端、前端、通知 payload 与文档。
- 规则停用、删除、改名不重写已产生事件的名称快照和证据。

### 11.3 老区域格式迁移

- 旧 `polygons` 结构必须可读。
- 生成 `zone_id` 时保持 `stream_id + calibration version + legacy key + legacy index` 的迁移映射可追溯；重复运行得到同一 ID。
- 如果用户在 UI 内编辑旧多边形，保存时保留现有 ID；若数据损坏或区域顺序无法可信匹配，应要求确认重建，而非静默将规则绑到另一个区域。
- 内置类型映射保持：`rest_zones`、`danger_zones`、`cat_zones`、`bathroom_zones`、`bedroom_zones`、`entry_zones`。注意 `entry_zones` 当前虽能标定，但没有对应硬编码规则。

## 12. 配置、性能、安全与运维

### 12.1 运行时状态和规则更新

- 规则保存成功后应立即影响新观测，不追溯触发历史；模拟接口是单独只读操作。
- 修改作用域、目标筛选、zone、进入/离开防抖参数或规则版本时，必须使受影响的挂起状态/冷却失效或按明确兼容策略重置，不能让旧 revision 的 PENDING_ENTER 在新规则下产生事件。
- 仅修改展示名称不需要重置区域状态，但业务事件应保留创建时规则名快照。
- 停用规则后停止新 match；已经确认并进入持久化交接流的 match 仍须完成物化和通知。
- 新规则和区域设置读取失败时应显示错误状态，不把失效引用悄悄解释为“无区域”。

### 12.2 性能与容量

- 按启用规则预编译索引：能力类型 → 相关规则；按摄像头/zone 缓存空间查询，避免每个观测扫描全部规则。
- 确认阈值、窗口命中、track state 和 dedup 集合均须有 TTL/容量上限；明确清理规则及每种状态的最长保留期。
- 规则/条件数量需设置经过压测确认的上限，API 拒绝超限定义；不采用未经测量的无限表达式/嵌套。
- 不把每一帧的完整 unmatched 解释写数据库。生产告警保存最小证据；调试模拟有速率限制和最大时间范围。
- 对 Redis 状态查写、规则匹配耗时、匹配/抑制/不可用计数、交接流积压量增加低基数指标。指标标签不包含 rule name、track ID 或用户数据等高基数值。

### 12.3 安全与隐私

- 规则定义是用户输入，必须执行 schema 白名单、尺寸限制、字段范围、字符串长度和 Unicode/空值校验。
- 禁止表达式注入和任意代码执行；规则动作只能引用已存在的通知渠道 ID/类型，不能保存渠道凭据。
- 摄像头、zone、规则 ID 的引用在服务端按登录主体验证；不能靠前端隐藏控件实现授权。
- 规则/证据不得包含摄像头源 URL、设备口令、Token、原始音频或不必要的人体姿态关键点。
- 规则修改留审计信息（用户、时间、revision、字段摘要）；不在日志中打印敏感 payload 或通知 webhook 完整 URL。

### 12.4 可观测性

建议提供：规则加载数量/错误、不可用规则数量及原因、evaluation 总量和耗时分布、每类 trigger match/抑制数、区域状态数/过期数、Redis 交接流 pending/lag、materializer 重试数、Outbox 延迟。告警用户可见事件需要说明规则版本；服务日志用于排障但不记录不必要的原始影像数据。

Redis 管理和 runbook 同步更新：新增 `rule_state:*`、去重键、确认/窗口 key 和 `rule.matches` stream 的类别、保护状态、TTL、清理影响、外部 Redis 7 所需权限。清理短期状态会重置驻留/确认进度，界面和文档必须说明后果，且不得删除待处理 transition match。

## 13. 测试与验收计划

### 13.1 单元测试

- RuleDefinition JSON 解析、版本升级、未知字段/操作符/能力拒绝和边界值验证。
- Capability 与 payload 属性类型映射，涵盖 PET 的 `cat`/`dog` 区分和缺失 species。
- 点在多边形内、外、边界、凹多边形、无效点和归一化范围验证。
- 状态机：基线初始化不发进入；进/出 hit 确认；进出抖动；驻留阈值一次性触发和重复提醒；重入产生新 visit。
- 观测重复、乱序、相同毫秒时间戳、缺 bbox、track/session 变化、标定变更、状态过期和时钟异常。
- 不同 cooldown scope、不同 track/zone 独立性、同一 episode 多次阈值和多规则同时命中。
- 置信度门槛边界、模式/时段、音频不支持区域条件和模型不可用解释。

### 13.2 存储与集成测试

- SQLite/PostgreSQL 均能建表、迁移、CRUD、分页、revision 并发校验和软删除。
- 从空库、旧 `alert_rules` 部分配置、旧区域多边形、重复迁移和回滚升级验证配置无损。
- 检测消息重复、处理进程在状态迁移后/数据库物化后崩溃、pending recovery、match stream 重试，均不丢失已确认事件、不重复通知。
- BusinessEvent + Outbox + event clip job 的幂等/事务语义与现有管道保持一致。
- Redis Embedded 和 Redis 7 的 Lua/Stream/TTL 行为；Redis 暂不可用时状态型规则进入明确降级状态。
- Calibration stale、PTZ reset、session close/reopen 不产生伪入区、伪离区或跨 session 停留时间。

### 13.3 API / 前端 / 端到端测试

- 私有 API 的未认证、同源校验、非法摄像头/zone 引用、未知字段与字段级错误。
- 能力目录在模型已安装、缺失、禁用、音轨不可用和状态恢复下返回准确状态。
- 表单无障碍、可读摘要、错误定位、revision 冲突、危险区域删除提示和重复规则提示。
- 猫的端到端序列：区外基线 → 连续两次区内 → 进入告警 → 驻留超时 → 短遮挡恢复 → 连续两次区外 → 离开告警带估算时间。
- 狗处于相同区域不会命中“猫”规则；无 bbox 音频规则不显示/不接受区域条件。
- SSE 事件带新字段时详情展示正确；旧 SSE/历史业务事件无新增字段时仍正常。
- 模拟结果对历史不完整数据显示范围与限制，不得将“没有检测记录”误报为“区域外”。

### 13.4 人工验收与现场验证

使用实际猫狗录像覆盖：边界慢走、贴边停留、快速穿越、部分遮挡、多人/多宠物同画面、动物互相遮挡、低光、摄像头画面裁切、PTZ 转动、网络断流和分析重启。记录误报/漏报，调整默认防抖参数；默认值不应在没有素材验证前宣称适用于所有摄像头。

一期通过标准：

1. 用户能创建猫专属的区域进入、区域离开和驻留超时规则，无需修改代码。
2. 进入/离开各对一次 visit 最多发一次；边界抖动不会快速反复报警。
3. 猫规则不匹配狗；无 bbox 音频类别不会被当作空间目标。
4. 短遮挡处理符合已公开宽限语义；跟踪超时/重启不会伪造离开或继续累加未知时段。
5. 规则对应的 BusinessEvent、Outbox、SSE、快照/剪辑遵守现有可靠链路且可追溯规则版本。
6. 旧安装规则与历史事件继续可用，SQLite 与 PostgreSQL 迁移通过。
7. 模型缺失、标定失效、Redis 状态不可用时，界面明确说明规则没有正常执行。

## 14. 分阶段实施路线

### Phase 0：契约与能力目录

- 补齐 `POSE` 等实际事件与 JSON Schema/Protobuf/OpenAPI/types 的一致性检查。
- 建立 CapabilityCatalog 和运行状态响应；确认 enabled detector、模型状态、音轨状态来源。
- 定义 RuleDefinition v1、Zone ID 迁移方案、证据字段和校验边界。
- 增加典型观测 fixtures，锁定现有默认规则语义。

**交付验收：** 新能力可从 API 发现；模型 unavailable 不会被显示为 active；规则 schema 有 golden fixtures 与版本说明。

### Phase 1：规则存储和现有规则适配

- 新增规则表、revision/审计和 DB migration。
- 将旧 alert settings 映射为 builtin RuleDefinitions，创建旧 API adapter。
- 实现 validator、rule repository、stateless evaluator 和稳定 rule match ID。
- 让现有固定规则先以 builtin definition 运行，并保证旧事件类型、严重级别、窗口和冷却默认值一致。

**交付验收：** 现有规则的行为测试通过；旧配置迁移幂等；错误定义被拒绝；旧前端兼容。

### Phase 2：稳定 Zone ID 与状态型区域事件

- 校验/迁移旧标定格式，后端生成稳定 zone ID；将自定义类型从浏览器本地配置转为服务端配置。
- 建立区域解析、session-scoped 状态机、防抖、遮挡宽限、track lost 与校准重置。
- 用 Redis 原子状态 + durable match handoff（或经证明安全的替代方案）产出 `zone.entered` / `zone.exited` / `zone.dwell_threshold`。
- 扩展事件证据和去重范围；更新 Redis Admin/runbook。

**交付验收：** 猫进/出/驻留端到端序列、重复消费/进程恢复、PTZ/重启/断流测试通过。

### Phase 3：可视化规则编辑器与通知解释

- 告警页面提供模板、自定义创建、区域选择、类型属性筛选、时间语义和动作配置。
- 展示规则摘要、可用状态、保存 revision、解释触发原因和规则详情。
- 历史试运行提供限定数据范围和不完整提示。
- 保留内置默认模板；运行一段时间后再决定旧 UI/API 的弃用节奏。

**交付验收：** 用户可在浏览器完整创建并保存猫区域规则，不通过数据库手工操作；旧告警/通知流程未回归。

### Phase 4：高级表达能力（后续）

- 受限 OR 条件组、跨信号组合、缺席/未检测窗口、规则组和汇总告警。
- 更高质量的实体关联、可配置 bbox 锚点/重叠阈值、声音分区/声源定位。
- 更完整的历史仿真、规则命中统计和建议阈值。
- 规则模板导入/导出与跨摄像头复制，带引用校验和版本兼容。

高级功能必须建立在一期事件语义、可靠性、证据和能力目录稳定之后，不应在第一版引入任意规则脚本。

## 15. 实施任务清单

### 后端与契约

- [ ] 审计 `DetectionType`、Analyzer 事件、Protobuf、JSON Schema、BFF payload 映射的一致性。
- [ ] 定义并实现能力目录及 runtime status。
- [ ] 定义 `RuleDefinition v1`、类型化条件、默认值、校验错误结构和摘要生成器。
- [ ] 设计规则表、revision 表、迁移、SQLite/PostgreSQL 双实现和回滚策略。
- [ ] 设计稳定 zone ID 与旧多边形兼容升级。
- [ ] 实现区域状态机、幂等处理、TTL、标定/session/track reset。
- [ ] 实现可靠 match handoff 和物化 Consumer，复用 BusinessEvent/Outbox/media/SSE 管道。
- [ ] 为事件记录 `rule_id`、revision 和最小化 evidence。
- [ ] 更新 API、Schema、OpenAPI、Redis 管理、指标、runbook 和通知 payload。

### 前端

- [ ] 将区域 ID、服务端自定义区域类型接入标定页，兼容旧类型/多边形。
- [ ] 新增 capability 查询及可用状态展示。
- [ ] 将告警固定清单拆为“默认模板 + 自定义规则”。
- [ ] 实现规则创建/编辑/复制/停用/归档和人类可读摘要。
- [ ] 实现引用删除阻止、revision 冲突、schema 错误定位和重复规则提示。
- [ ] 在事件详情展示规则版本、区域访问时间和估算时长。
- [ ] 增加历史模拟入口及数据不完整提示。

### 测试与交付

- [ ] 更新 Go/Python/TypeScript 类型和契约 fixtures。
- [ ] 新增状态机、SQLite/PostgreSQL、Redis Lua/Streams、Outbox 幂等测试。
- [ ] 新增规则 API 权限、越权 zone 引用和失效能力测试。
- [ ] 新增告警 UI 交互/无障碍/build 测试。
- [ ] 完成真实视频人工验证与默认防抖参数记录。
- [ ] 更新 README 功能说明、`docs/contracts.md`、`docs/frontend-api-coverage.md` 与 `docs/runbook.md`。
- [ ] 准备发布迁移、回滚、降级提示及旧 API 弃用说明。

## 16. 实施前需要产品确认的决策

本设计给出推荐默认值，但正式开发前建议对下列产品语义作出明确决定并写入 API/help：

1. **启动基线：** Analyzer 新 session 中第一次看到区域内目标时，默认不发进入告警（本文建议如此）；是否提供“启动时已在区域内也告警”选项？
2. **失联处理：** track lost 超过宽限时只结束为不完整访问且不发离开告警（本文建议如此）；用户是否要另设“宠物从摄像头画面中消失”告警？这应是另一种检测事件。
3. **停留时间：** 短遮挡宽限内的时间是否计入估算停留（本文建议计入），以及 UI 是否同时显示估算范围。
4. **通知渠道：** 一期规则继承当前全局渠道，还是允许在现有渠道中选择子集？不建议为每条规则重复填写 webhook/飞书密钥。
5. **规则范围：** 一期是否只允许指定单摄像头，或需立即支持多摄像头/跨摄像头规则？区域与 track 状态本质上按摄像头独立。
6. **冷却默认值：** 区域 enter/exit 默认是否每次 visit 触发一次且不加摄像头级冷却；本文建议如此。
7. **规则删除：** 自定义规则采用软删除、历史告警保留；builtin 使用停用/恢复默认；本文建议如此。
8. **置信度：** MVP 是否接受“规则级门槛不能低于现有全局门槛”的限制；若不接受，需将阈值过滤重新设计为 per-capability/per-rule，而非只改 UI。

这些决策不应阻塞 Phase 0 的契约、能力目录和状态机技术验证，但应在 Phase 2/3 进入产品开发前定稿。

## 17. 关键代码与契约参考

以下是方案编写时核对的现有位置；文件路径随具体实现调整：

- Analyzer 事件与跟踪：`analyzer/analyzer/detectors/pipeline.py`、`analyzer/analyzer/detectors/tracker.py`、`analyzer/analyzer/models/`。
- 告警研判与规则参数：`bff/internal/rules/engine.go`、`bff/internal/rules/settings.go`。
- 检测消费者与告警物化：`bff/internal/events/consumer.go`。
- 区域标定与告警设置 UI：`web/src/views/CalibrationView.vue`、`web/src/views/AlertsView.vue`。
- 现有标定和事件表：`bff/migrations/001_init.sql`、`bff/internal/store/store.go`。
- HTTP 路由/API 类型：`bff/internal/httpapi/router.go`、`api/openapi/bff.yaml`、`web/src/api/client.ts`。
- 事件 Schema：`api/schema/detection_event.json`、`api/schema/business_event.json`。

本设计是提案，不能替代实现后的接口契约、迁移说明和上线 runbook。每个 Phase 完成时应同步更新相应源文档，避免设计稿与实际行为长期偏离。
