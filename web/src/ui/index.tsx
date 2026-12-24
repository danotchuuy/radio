// The application's component layer. Screens import from here and never from the component
// library directly, so replacing the library (the design names shadcn/ui as the fallback)
// means rewriting this one folder.
import { forwardRef, type AnchorHTMLAttributes, type ReactNode } from 'react'
import { Link as RouterLink } from 'react-router'
import { AlertDialog } from '@astryxdesign/core/AlertDialog'
import { Badge as AxBadge } from '@astryxdesign/core/Badge'
import { Banner } from '@astryxdesign/core/Banner'
import { Button as AxButton } from '@astryxdesign/core/Button'
import { Card as AxCard } from '@astryxdesign/core/Card'
import { CheckboxInput } from '@astryxdesign/core/CheckboxInput'
import { Dialog as AxDialog, DialogHeader } from '@astryxdesign/core/Dialog'
import { DropdownMenu } from '@astryxdesign/core/DropdownMenu'
import { EmptyState as AxEmptyState } from '@astryxdesign/core/EmptyState'
import { Heading as AxHeading } from '@astryxdesign/core/Heading'
import { Link as AxLink, LinkProvider } from '@astryxdesign/core/Link'
import { ProgressBar } from '@astryxdesign/core/ProgressBar'
import { Selector } from '@astryxdesign/core/Selector'
import { Spinner as AxSpinner } from '@astryxdesign/core/Spinner'
import { Tab, TabList } from '@astryxdesign/core/TabList'
import { Table } from '@astryxdesign/core/Table'
import { Text as AxText } from '@astryxdesign/core/Text'
import { TextArea as AxTextArea } from '@astryxdesign/core/TextArea'
import { TextInput } from '@astryxdesign/core/TextInput'
import { Theme } from '@astryxdesign/core/theme'
import { useToast as useAxToast } from '@astryxdesign/core/Toast'
import { neutralTheme } from '@astryxdesign/theme-neutral/built'

export type Tone = 'neutral' | 'info' | 'success' | 'warning' | 'error'

/** Adapts the router's link to the shape the component library expects (`href`). */
const RouterAnchor = forwardRef<HTMLAnchorElement, AnchorHTMLAttributes<HTMLAnchorElement>>(function RouterAnchor(
  { href, ...rest },
  ref,
) {
  const external = !href || /^([a-z][a-z0-9+.-]*:|\/\/)/i.test(href) || href.startsWith('/api/') || rest.target === '_blank'
  if (external) return <a ref={ref} href={href} {...rest} />
  return <RouterLink ref={ref} to={href} {...rest} />
})

export function UiProvider({ children, mode = 'system' }: { children: ReactNode; mode?: 'light' | 'dark' | 'system' }) {
  return (
    <Theme theme={neutralTheme} mode={mode}>
      <LinkProvider component={RouterAnchor}>{children}</LinkProvider>
    </Theme>
  )
}

export function Button(props: {
  label: string
  variant?: 'primary' | 'secondary' | 'ghost' | 'destructive'
  size?: 'sm' | 'md' | 'lg'
  type?: 'button' | 'submit'
  onClick?: () => void
  href?: string
  loading?: boolean
  disabled?: boolean
  icon?: ReactNode
  iconOnly?: boolean
  target?: string
}) {
  return (
    <AxButton
      label={props.label}
      variant={props.variant ?? 'secondary'}
      size={props.size ?? 'md'}
      type={props.type ?? 'button'}
      onClick={props.onClick}
      href={props.href}
      target={props.target}
      rel={props.target === '_blank' ? 'noopener noreferrer' : undefined}
      isLoading={props.loading}
      isDisabled={props.disabled}
      icon={props.icon}
      isIconOnly={props.iconOnly}
    />
  )
}

type FieldBase = {
  label: string
  value: string
  onChange: (value: string) => void
  description?: string
  error?: string | null
  required?: boolean
  optional?: boolean
  disabled?: boolean
  placeholder?: string
  name?: string
  autoComplete?: string
  autoFocus?: boolean
  hideLabel?: boolean
}

const status = (error?: string | null) => (error ? ({ type: 'error', message: error } as const) : undefined)

export function TextField(props: FieldBase & { type?: 'text' | 'password' | 'email' | 'search' | 'url'; onEnter?: () => void }) {
  return (
    <TextInput
      type={props.type ?? 'text'}
      label={props.label}
      value={props.value}
      onChange={(v) => props.onChange(v)}
      description={props.description}
      status={status(props.error)}
      isRequired={props.required}
      isOptional={props.optional}
      isDisabled={props.disabled}
      placeholder={props.placeholder}
      htmlName={props.name}
      autoComplete={props.autoComplete}
      hasAutoFocus={props.autoFocus}
      isLabelHidden={props.hideLabel}
      onEnter={props.onEnter}
      width="100%"
    />
  )
}

export function TextArea(props: FieldBase & { rows?: number }) {
  return (
    <AxTextArea
      label={props.label}
      value={props.value}
      onChange={(v) => props.onChange(v)}
      description={props.description}
      status={status(props.error)}
      isRequired={props.required}
      isOptional={props.optional}
      isDisabled={props.disabled}
      placeholder={props.placeholder}
      htmlName={props.name}
      rows={props.rows ?? 4}
      width="100%"
    />
  )
}

export function Checkbox(props: {
  label: string
  checked: boolean
  onChange: (checked: boolean) => void
  description?: string
  error?: string | null
  required?: boolean
  disabled?: boolean
}) {
  return (
    <CheckboxInput
      label={props.label}
      value={props.checked}
      onChange={(v) => props.onChange(v)}
      description={props.description}
      status={status(props.error)}
      isRequired={props.required}
      isDisabled={props.disabled}
    />
  )
}

export function Select<V extends string>(props: {
  label: string
  value: V
  onChange: (value: V) => void
  options: { value: V; label: string }[]
  hideLabel?: boolean
  disabled?: boolean
  width?: number | string
}) {
  return (
    <Selector
      label={props.label}
      value={props.value}
      options={props.options}
      onChange={(v) => {
        if (v !== null) props.onChange(v as V)
      }}
      isLabelHidden={props.hideLabel}
      isDisabled={props.disabled}
      width={props.width}
    />
  )
}

export function Dialog(props: { open: boolean; onClose: () => void; title: string; subtitle?: string; children: ReactNode; width?: number }) {
  return (
    <AxDialog isOpen={props.open} onOpenChange={(o) => !o && props.onClose()} purpose="form" width={props.width ?? 520}>
      <DialogHeader title={props.title} subtitle={props.subtitle} onOpenChange={(o) => !o && props.onClose()} />
      <div className="dialog-body">{props.children}</div>
    </AxDialog>
  )
}

export function ConfirmDialog(props: {
  open: boolean
  onClose: () => void
  title: string
  description: string
  confirmLabel: string
  destructive?: boolean
  loading?: boolean
  onConfirm: () => void | Promise<void>
}) {
  return (
    <AlertDialog
      isOpen={props.open}
      onOpenChange={(o) => !o && props.onClose()}
      title={props.title}
      description={props.description}
      actionLabel={props.confirmLabel}
      actionVariant={props.destructive ? 'destructive' : 'primary'}
      isActionLoading={props.loading}
      onAction={props.onConfirm}
    />
  )
}

export type Column<T> = {
  key: string
  header: string
  cell?: (row: T) => ReactNode
  align?: 'start' | 'center' | 'end'
}

export function DataTable<T extends object>(props: {
  label: string
  rows: T[]
  columns: Column<T>[]
  rowKey: (row: T) => string | number
  empty?: ReactNode
}) {
  type Row = T & Record<string, unknown>
  return (
    <div className="table-wrap" role="region" aria-label={props.label} tabIndex={0}>
      <Table<Row>
        data={props.rows as Row[]}
        idKey={(row) => props.rowKey(row)}
        columns={props.columns.map((c) => ({
          key: c.key,
          header: c.header,
          align: c.align,
          renderCell: c.cell ? (row: Row) => c.cell!(row) : undefined,
        }))}
        hasHover
        emptyState={props.empty ?? false}
      />
    </div>
  )
}

export function Menu(props: {
  label: string
  variant?: 'secondary' | 'ghost'
  size?: 'sm' | 'md'
  items: { label: string; onSelect?: () => void; href?: string; destructive?: boolean; disabled?: boolean }[]
}) {
  return (
    <DropdownMenu
      button={{ label: props.label, variant: props.variant ?? 'ghost', size: props.size ?? 'md' }}
      alignment="end"
      items={props.items.map((i) => ({
        label: i.label,
        onClick: i.onSelect,
        href: i.href,
        isDisabled: i.disabled,
        variant: i.destructive ? ('destructive' as const) : undefined,
      }))}
    />
  )
}

export function Notice(props: { tone: Exclude<Tone, 'neutral'>; title: ReactNode; children?: ReactNode; action?: ReactNode; onDismiss?: () => void }) {
  return (
    <Banner
      status={props.tone}
      title={props.title}
      description={props.children}
      endContent={props.action}
      isDismissable={!!props.onDismiss}
      onDismiss={props.onDismiss}
    />
  )
}

export function Badge({ tone = 'neutral', children }: { tone?: Tone; children: ReactNode }) {
  return <AxBadge variant={tone} label={children} />
}

export function Spinner({ label, size = 'md' }: { label: string; size?: 'sm' | 'md' | 'lg' }) {
  return <AxSpinner size={size} aria-label={label} />
}

export function EmptyState(props: { title: string; description?: string; actions?: ReactNode; compact?: boolean }) {
  return <AxEmptyState title={props.title} description={props.description} actions={props.actions} isCompact={props.compact} headingLevel={2} />
}

export function Card({ children, padding = 4, muted }: { children: ReactNode; padding?: 0 | 2 | 3 | 4 | 5 | 6; muted?: boolean }) {
  return (
    <AxCard padding={padding} variant={muted ? 'muted' : 'default'}>
      {children}
    </AxCard>
  )
}

export function Tabs<V extends string>(props: { label: string; value: V; onChange: (v: V) => void; tabs: { value: V; label: string }[] }) {
  return (
    <TabList value={props.value} onChange={(v) => props.onChange(v as V)} aria-label={props.label}>
      {props.tabs.map((t) => (
        <Tab key={t.value} value={t.value} label={t.label} />
      ))}
    </TabList>
  )
}

export function Progress(props: { label: string; value?: number; max?: number; tone?: 'accent' | 'success' | 'error' }) {
  return (
    <ProgressBar
      label={props.label}
      value={props.value}
      max={props.max ?? 1}
      isIndeterminate={props.value === undefined}
      variant={props.tone ?? 'accent'}
      hasValueLabel={props.value !== undefined}
      formatValueLabel={(v, m) => `${Math.round((v / m) * 100)}%`}
    />
  )
}

export function Heading({ level, children, size }: { level: 1 | 2 | 3 | 4; children: ReactNode; size?: 1 | 2 | 3 | 4 }) {
  return (
    <AxHeading level={size ?? level} accessibilityLevel={level}>
      {children}
    </AxHeading>
  )
}

export function Text(props: { children: ReactNode; muted?: boolean; small?: boolean; as?: 'p' | 'span' | 'div' }) {
  return (
    <AxText as={props.as ?? 'p'} type={props.small ? 'supporting' : 'body'} color={props.muted ? 'secondary' : 'primary'}>
      {props.children}
    </AxText>
  )
}

/** In-app links use the router; anything else is a normal anchor. */
/**
 * Sign in with Apple, drawn as Apple's guidelines ask: the Apple logo and an approved title
 * ("Continue with Apple") in a black button as tall and as wide as the other sign-in buttons.
 * A plain link: the server redirects to Apple and back.
 */
export function AppleButton({ href, label = 'Continue with Apple' }: { href: string; label?: 'Continue with Apple' | 'Sign in with Apple' | 'Sign up with Apple' }) {
  return (
    <a className="apple-button" href={href}>
      <svg viewBox="0 0 24 24" width="17" height="17" aria-hidden="true" focusable="false">
        <path
          fill="currentColor"
          d="M12.152 6.896c-.948 0-2.415-1.078-3.96-1.04-2.04.027-3.91 1.183-4.961 3.014-2.117 3.675-.546 9.103 1.519 12.09 1.013 1.454 2.208 3.09 3.792 3.039 1.52-.065 2.09-.987 3.935-.987 1.831 0 2.35.987 3.96.948 1.637-.026 2.676-1.48 3.676-2.948 1.156-1.688 1.636-3.325 1.662-3.415-.039-.013-3.182-1.221-3.22-4.857-.026-3.04 2.48-4.494 2.597-4.559-1.429-2.09-3.623-2.324-4.39-2.376-2-.156-3.675 1.09-4.61 1.09zM15.53 3.83c.843-1.012 1.4-2.427 1.245-3.83-1.207.052-2.662.805-3.532 1.818-.78.896-1.454 2.338-1.273 3.714 1.338.104 2.715-.688 3.559-1.701"
        />
      </svg>
      <span>{label}</span>
    </a>
  )
}

export function Link(props: { to: string; children: ReactNode; external?: boolean; standalone?: boolean }) {
  return (
    <AxLink href={props.to} isExternalLink={props.external} isStandalone={props.standalone} target={props.external ? '_blank' : undefined}>
      {props.children}
    </AxLink>
  )
}

export function useToast() {
  const show = useAxToast()
  return (message: string, opts: { tone?: 'info' | 'error' } = {}) => {
    show({ body: message, type: opts.tone ?? 'info' })
  }
}
