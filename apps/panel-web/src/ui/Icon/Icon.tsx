import styles from '@/ui/Icon/Icon.module.css'
import sprite from '@/ui/Icon/icons.svg?no-inline'

export type IconName =
  | 'chevronDown' | 'chevronUp' | 'chevronLeft' | 'chevronRight' | 'arrowRight' | 'close' | 'more' | 'plus'
  | 'filter' | 'copy' | 'external' | 'power' | 'rotateLeft' | 'key' | 'lock' | 'ban'
  | 'trash' | 'dice' | 'density' | 'fullscreen' | 'columns' | 'grip' | 'pinLeft' | 'pinRight'
  | 'sort' | 'sortDown' | 'sortUp' | 'arrowUp' | 'arrowDown' | 'phone' | 'search' | 'calendar'
  | 'check' | 'eye' | 'eyeOff' | 'warn' | 'refresh' | 'logout' | 'panelOpen' | 'panelClose'
  | 'book' | 'heart' | 'star' | 'telegram' | 'discord' | 'github' | 'overview' | 'users'
  | 'squads' | 'profiles' | 'hosts' | 'nodes' | 'routes' | 'outbounds' | 'geo' | 'requests'
  | 'journal' | 'queues' | 'settings' | 'wifi' | 'userCheck' | 'calendarSoon' | 'traffic' | 'trendUp'
  | 'trendDown' | 'server' | 'cpu' | 'memory' | 'disk' | 'pulse' | 'info'

type IconSize = 'sm' | 'md' | 'lg' | 'xl'

export interface IconProps {
  name: IconName
  size?: IconSize
}

/** Decorative: the control around it carries the name for a screen reader. */
export function Icon({ name, size = 'lg' }: IconProps) {
  return (
    <svg className={`${styles.icon} ${styles[size]}`} viewBox="0 0 24 24" aria-hidden="true">
      <use href={sprite + '#' + name} />
    </svg>
  )
}
