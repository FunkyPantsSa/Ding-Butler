<template>
  <div class="cleanup-center">
    <h2 class="cleanup-title">清理中心</h2>
    <DataRetentionPanel />
    <RecordingManagementPanel />

    <details class="card cleanup-intro">
      <summary>分类清理入口与影响范围</summary>
      <p>按需要回收空间与历史数据。连续录像支持后台执行，关闭或刷新页面后仍会继续；再次进入这里可以查看进度和最近结果。</p>
      <ul class="cleanup-options">
        <li v-for="option in cleanupOptions" :key="option.to">
          <h3>{{ option.title }}</h3>
          <dl>
            <div><dt>清理范围</dt><dd>{{ option.scope }}</dd></div>
            <div><dt>数据库影响</dt><dd>{{ option.impact }}</dd></div>
          </dl>
          <RouterLink :to="option.to" class="btn">{{ option.action }}</RouterLink>
        </li>
      </ul>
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

const cleanupOptions = [
  {
    title: '连续录像', scope: '符合保留时长的录像、对应 RustFS / S3 对象与本地缓存',
    impact: '同步移除对应录像索引、归档记录与临时回放引用', action: '录像后台任务', to: '#recording-management',
  },
  {
    title: '原始检测 / 已完成历史', scope: '按范围预览后删除历史记录；图片和视频实体仍保留',
    impact: '仅所选检测与允许清理的已完成告警关联记录', action: '预览数据库清理', to: '/database',
  },
  {
    title: '未引用图片 / 事件片段', scope: '超过保留期且已解除数据库引用的素材',
    impact: '只核验引用，不连带删除告警或配置', action: '预览媒体回收', to: '/storage',
  },
  {
    title: 'Redis 缓存', scope: '项目的规则窗口、冷却与近期状态缓存；可能再次触发告警',
    impact: '不删除业务数据库记录', action: '单独维护缓存', to: '/redis',
  },
]
</script>

<style scoped>
.cleanup-center { display: grid; gap: 20px; min-width: 0; }
.cleanup-title { margin: 0; }
h3 { margin: 0 0 12px; font-size: 17px; }
p, li { font-size: 13px; line-height: 1.8; }
p { margin: 10px 0 0; }
a { color: var(--accent); }
.muted { color: var(--muted); }
.cleanup-options { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 285px), 1fr)); gap: 10px; list-style: none; margin: 16px 0; padding: 0; }
.cleanup-options li { display: grid; justify-items: start; align-content: start; gap: 8px; padding: 12px; border: 1px solid var(--border); border-radius: 9px; }
.cleanup-options h3 { margin: 0; font-size: 15px; }
.cleanup-options dl, .cleanup-options dd { margin: 0; }
.cleanup-options dl { display: grid; gap: 6px; }
.cleanup-options dt { color: var(--muted); font-weight: 600; }
.cleanup-options .btn { min-height: 44px; }
ol { margin: 0; padding-left: 22px; }
ol li + li { margin-top: 8px; }
summary { cursor: pointer; font-weight: 650; }
</style>
