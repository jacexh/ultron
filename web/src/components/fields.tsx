import { Description, Label, ListBox, NumberField, Select } from '@heroui/react'

interface NumProps {
  /** A visible label, or only an accessible one. */
  label?: string
  ariaLabel?: string
  value: number
  onChange: (n: number) => void
  unit?: string
  hint?: string
  min?: number
  /** Whole numbers only. */
  integer?: boolean
}

/** A number with its unit beside it. */
export function Num({ label, ariaLabel, value, onChange, unit, hint, min = 0, integer }: NumProps) {
  return (
    <NumberField
      aria-label={label ? undefined : ariaLabel}
      className="w-full"
      formatOptions={integer ? { maximumFractionDigits: 0 } : { maximumFractionDigits: 3 }}
      minValue={min}
      value={Number.isFinite(value) ? value : undefined}
      variant="secondary"
      onChange={(n) => onChange(n ?? 0)}
    >
      {label && <Label>{label}</Label>}
      <NumberField.Group style={unit ? { gridTemplateColumns: '1fr auto' } : undefined}>
        <NumberField.Input className="num min-w-0" />
        {unit && <span className="shrink-0 pe-3 text-sm text-muted">{unit}</span>}
      </NumberField.Group>
      {hint && <Description>{hint}</Description>}
    </NumberField>
  )
}

interface PickProps<T extends string> {
  label?: string
  ariaLabel?: string
  value: T
  onChange: (v: T) => void
  options: [T, string][]
  isDisabled?: boolean
}

/** One of a few options. */
export function Pick<T extends string>({ label, ariaLabel, value, onChange, options, isDisabled }: PickProps<T>) {
  return (
    <Select aria-label={label ? undefined : ariaLabel} className="w-full" isDisabled={isDisabled} value={value} variant="secondary" onChange={(k) => k != null && onChange(String(k) as T)}>
      {label && <Label>{label}</Label>}
      <Select.Trigger>
        <Select.Value />
        <Select.Indicator />
      </Select.Trigger>
      <Select.Popover>
        <ListBox>
          {options.map(([id, text]) => (
            <ListBox.Item key={id} id={id} textValue={text}>
              {text}
              <ListBox.ItemIndicator />
            </ListBox.Item>
          ))}
        </ListBox>
      </Select.Popover>
    </Select>
  )
}
