import { Instance } from './api'

export type Look = { name: string; className: 'stable' | 'next' | 'trial' | 'reverted' | 'lost'; glyph: string }

export const looks: Record<Look['className'], Look> = {
  stable: { name: 'Stable version', className: 'stable', glyph: '' },
  trial: { name: 'New version, on trial', className: 'trial', glyph: '◌' },
  next: { name: 'New version', className: 'next', glyph: '●' },
  reverted: { name: 'Went back by itself', className: 'reverted', glyph: '↩' },
  lost: { name: 'Not responding', className: 'lost', glyph: '?' },
}

export function look(i: Instance): Look {
  switch (i.targetStatus) {
    case 'REVERTED':
      return looks.reverted
    case 'LOST':
      return looks.lost
    case 'APPLIED':
      return looks.next
    case 'ASSIGNED':
      return looks.trial
  }
  return i.online ? looks.stable : looks.lost
}

export function tally(instances: Instance[]): Record<Look['className'], number> {
  const n = { stable: 0, trial: 0, next: 0, reverted: 0, lost: 0 }
  for (const i of instances) n[look(i).className]++
  return n
}
