import type { common as enCommon } from '../en/common.ts';

export const common = {
  langEnglish: 'English',
  langZhCN: '简体中文',
  close: '关闭',
  followSystem: '跟随系统（{lang}）',
  authTokenPrompt: 'TableFold 服务端需要访问令牌 (TABLEFOLD_AUTH_TOKEN / 启动日志令牌)：',
  exportFailedHttp: '导出失败 (HTTP {status})',
  errorBoundaryTitle: '界面渲染异常（已拦截，避免黑屏）',
  errorBoundaryDesc:
    '你的数据库连接配置、分表规则和本地 SQLite 目录缓存均安全无损。可点击下方按钮恢复界面，或复制错误栈用于排查。',
  errorBoundaryCopy: '复制错误栈',
  errorBoundaryResetTabs: '重置标签并重载',
  errorBoundaryCloseTab: '关闭当前标签',
  errorBoundaryRecover: '恢复界面',
  rulePackCleared: '已清空 {schema} 的分表规则包（已恢复默认折叠）',
  rulePackSaved: '已保存并应用到 {schema}：{name}（{count} 条规则）',
  rulePackValidated: '校验通过（{version}）：{name}（{count} 条规则）',
  currentSchemaFallback: '当前库',
  manualWherePlaceholder: '/* 请手动填写精确条件（当前表无主键/唯一键） */',
  manualWhereHint: '-- 提示: 当前表缺少主键或非空唯一键，请务必补全 WHERE 条件后再执行。',
} as const satisfies Record<keyof typeof enCommon, string>;
