// The icons a model record can name. One registry serves both renderers: the
// DOM draws an icon from its node list (AppIcon.vue), and the diagram canvas
// gets the same node list as an SVG data URI.
import {
  Activity, Archive, BadgeCheck, Bell, BellRing, BookOpen, Bot, Boxes, Brain, Cable, CalendarClock,
  ChartColumn, Check, CircleDollarSign, ClipboardCheck, Clock, Cloud, Container, Cpu, Database, EthernetPort, Eye,
  FileChartColumn, FileCog, FileKey, FileText, Filter, Fingerprint, FolderGit2, FolderOpen, Gauge, GitBranch, Globe,
  Grid3x3, HardDrive, House, Inbox, Info, KeyRound, Laptop, Layers, LayoutDashboard, Library, ListChecks, ListOrdered,
  LockKeyhole, Mail, Map, MessageCircle, MessagesSquare, Milestone, Monitor, Network, NotebookPen, Package, Play, Plug,
  Radio, RefreshCw, Rocket, Route, Router, Scale, ScrollText, Search, Send, Server, Settings, Shield, ShieldCheck,
  Shuffle, Siren, Smartphone, Sparkles, Split, Stethoscope, Table, Tags, Terminal, Timer, User, UserCheck, Users,
  Vault, Wallet, Waypoints, Webhook, Workflow, Zap,
  type IconNode,
} from 'lucide'

export const ICONS = {
  activity: Activity, archive: Archive, badge: BadgeCheck, bell: Bell, 'bell-ring': BellRing,
  book: BookOpen, bot: Bot, boxes: Boxes, brain: Brain, cable: Cable, calendar: CalendarClock,
  chart: ChartColumn, check: Check, dollar: CircleDollarSign, clipboard: ClipboardCheck, clock: Clock, cloud: Cloud,
  container: Container, cpu: Cpu, database: Database, ethernet: EthernetPort, eye: Eye,
  report: FileChartColumn, 'file-cog': FileCog, 'file-key': FileKey, file: FileText,
  filter: Filter, fingerprint: Fingerprint, repo: FolderGit2, folder: FolderOpen, gauge: Gauge, git: GitBranch,
  globe: Globe, grid: Grid3x3, disk: HardDrive, home: House, inbox: Inbox, info: Info, key: KeyRound,
  laptop: Laptop, layers: Layers, dashboard: LayoutDashboard, library: Library, checklist: ListChecks,
  sequence: ListOrdered, lock: LockKeyhole, mail: Mail, map: Map, message: MessageCircle,
  chat: MessagesSquare, milestone: Milestone, monitor: Monitor, network: Network, note: NotebookPen,
  package: Package, play: Play,
  plug: Plug, radio: Radio, sync: RefreshCw, rocket: Rocket, route: Route, router: Router, scale: Scale,
  scroll: ScrollText, search: Search, send: Send, server: Server, settings: Settings, shield: Shield,
  'shield-check': ShieldCheck, shuffle: Shuffle, siren: Siren, phone: Smartphone, sparkles: Sparkles, split: Split,
  stethoscope: Stethoscope, table: Table, tags: Tags, terminal: Terminal, timer: Timer, user: User,
  'user-check': UserCheck, users: Users, vault: Vault, wallet: Wallet, waypoints: Waypoints,
  webhook: Webhook, workflow: Workflow, zap: Zap,
} satisfies Record<string, IconNode>

export type IconName = keyof typeof ICONS

export function iconNode(name: IconName): IconNode {
  return ICONS[name]
}

const ESCAPES: Record<string, string> = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }
const esc = (v: unknown) => String(v).replace(/[&<>"]/g, c => ESCAPES[c] ?? c)

// The inner markup of an icon: its shapes, without the <svg> wrapper.
export function iconMarkup(name: IconName): string {
  return iconNode(name)
    .map(([tag, attrs]) => `<${tag} ${Object.entries(attrs).map(([k, v]) => `${k}="${esc(v)}"`).join(' ')}/>`)
    .join('')
}
