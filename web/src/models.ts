import type { Client, Model } from './api.ts'
import type { Translate } from './i18n.ts'

export function clientName(id: Client, t: Translate) {
  return { opencode: 'OpenCode 2.x', 'cherry-studio': 'Cherry Studio', 'cc-switch': 'cc-switch',
    magpie: 'Magpie', api: t('direct') }[id]
}

function rateNumber(rate: number) {
  const fixed = rate.toFixed(2)
  return (Number(fixed) === rate ? fixed : String(rate)) + 'X'
}

export function rate(model: Pick<Model, 'min_rate' | 'max_rate'>, t: Translate) {
  const { min_rate: low, max_rate: high } = model
  if (low == null || high == null || low < 0 || high < low || !Number.isFinite(high) || !Number.isFinite(low)) {
    return { label: t('rateUnknown'), tone: 'muted' }
  }
  if (high === 0) return { label: '0.00X ' + t('free'), tone: 'success' }
  return { label: low === high ? rateNumber(low) : rateNumber(low) + ' – ' + rateNumber(high), tone: 'accent' }
}

export function contextSize(size: number, t: Translate) {
  if (!size) return t('contextUnknown')
  const amount = size % 1024 === 0 ? size / 1024 + 'K' : size % 1000 === 0 ? size / 1000 + 'K' : String(size)
  return amount + ' ' + t('context')
}
