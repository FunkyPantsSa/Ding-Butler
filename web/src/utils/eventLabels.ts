export const eventTypes = new Map([
  ['fall', '跌倒'], ['illness', '突发不适'], ['intrusion', '入侵'], ['fire', '火情'], ['smoke', '烟雾'],
  ['cry', '哭声'], ['child_danger', '儿童危险'], ['cat_zone', '宠物禁区'], ['zone_enter', '区域进入'],
  ['zone_exit', '区域离开'], ['zone_dwell', '区域驻留'], ['pet_presence', '宠物出现'],
  ['person_presence', '人员出现'], ['accumulated_dwell', '累计停留'],
])

export const severityLabels = { low: '低风险', medium: '中风险', high: '高风险' }

export function eventTypeName(type: string) {
  return eventTypes.get(type) || type
}

export function severityName(severity: string) {
  return Object.prototype.hasOwnProperty.call(severityLabels, severity)
    ? severityLabels[severity as keyof typeof severityLabels]
    : severity
}
