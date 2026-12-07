<template>
  <div class="cleanup-center">
    <h2 class="cleanup-title">清理中心</h2>
    <DataRetentionPanel />
    <RecordingManagementPanel />

    <details class="card cleanup-intro">
      <summary>分类清理入口与影响范围</summary>
      <p>按需要回收空间与历史数据。连续录像支持后台执行，关闭或刷新页面后仍会继续；再次进入这里可以查看进度和最近结果。</p>
      <div class="table-scroll" tabindex="0" aria-label="清理范围与数据库影响">
        <table>
          <thead><tr><th>清理内容</th><th>会删除什么</th><th>数据库影响</th><th>操作入口</th></tr></thead>
          <tbody>
            <tr><th scope="row">连续录像</th><td>符合保留时长的录像、对应 RustFS / S3 对象与本地缓存</td><td>同步移除对应录像索引、归档记录与临时回放引用</td><td><a href="#recording-management">录像后台任务</a></td></tr>
            <tr><th scope="row">原始检测 / 已完成历史</th><td>按范围预览后删除历史记录；图片和视频实体仍保留</td><td>仅所选检测与允许清理的已完成告警关联记录</td><td><RouterLink to="/database">预览数据库清理</RouterLink></td></tr>
            <tr><th scope="row">未引用图片 / 事件片段</th><td>超过保留期且已解除数据库引用的素材</td><td>只核验引用，不连带删除告警或配置</td><td><RouterLink to="/storage">预览媒体回收</RouterLink></td></tr>
            <tr><th scope="row">Redis 缓存</th><td>项目的规则窗口、冷却与近期状态缓存；可能再次触发告警</td><td>不删除业务数据库记录</td><td><RouterLink to="/redis">单独维护缓存</RouterLink></td></tr>
          </tbody>
        </table>
      </div>
      <p class="muted">摄像头配置、设置、标定底图以及仍被告警和待生成片段使用的录像受到保护。无法核验引用或文件状态时保留；执行前会再次核对。</p>
    </details>

    <section class="card cleanup-guide" aria-labelledby="cleanup-history-title">
      <h3 id="cleanup-history-title">回收旧告警素材</h3>
      <ol>
        <li>前往 <RouterLink to="/database">数据库清理</RouterLink>，选择“原始检测与已完成历史”，预览并确认删除允许清理的旧记录。未处理告警、待发送或失败通知、待生成片段会保留。</li>
        <li>完成后前往 <RouterLink to="/storage">媒体回收</RouterLink>，重新预览已经解除引用的旧图片和事件片段，再确认回收实体文件。</li>
      </ol>
      <p class="muted">连续录像后台任务只处理确认时的录像清单。分类入口的数据库、通用媒体和 Redis 清理分别提供独立的预览与确认流程。数据库删除记录后，文件大小可能暂时不变，空闲空间可供后续写入复用。</p>
      <p class="muted">任务中的释放字节表示删除对象的大小。S3 版本历史、存储回收延迟及计费规则会影响最终容量，应以存储服务的容量统计为准。</p>
    </section>
  </div>
</template>

<script setup lang="ts">
import DataRetentionPanel from '../components/DataRetentionPanel.vue'
import RecordingManagementPanel from '../components/RecordingManagementPanel.vue'
</script>

<style scoped>
.cleanup-center { display: grid; gap: 20px; min-width: 0; }
.cleanup-title { margin: 0; }
h3 { margin: 0 0 12px; font-size: 17px; }
p, li { font-size: 13px; line-height: 1.8; }
p { margin: 10px 0 0; }
a { color: var(--accent); }
.muted { color: var(--muted); }
.table-scroll { overflow-x: auto; margin: 20px 0; }
table { width: 100%; border-collapse: collapse; text-align: left; font-size: 13px; }
th, td { padding: 12px; border-bottom: 1px solid var(--border); line-height: 1.7; vertical-align: top; }
thead th { color: var(--muted); background: var(--panel-alt); font-weight: 500; white-space: nowrap; }
tbody th { min-width: 135px; }
td { min-width: 170px; }
td:last-child { min-width: 130px; }
ol { margin: 0; padding-left: 22px; }
li + li { margin-top: 8px; }
summary { cursor: pointer; font-weight: 650; }
</style>
