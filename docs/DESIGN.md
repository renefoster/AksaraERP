# Design rules

The look Rene approved on 2026-12-24. Values: [`web/src/styles/tokens.css`](../web/src/styles/tokens.css).
Sample screens (private to Rene): https://claude.ai/artifact/S6VkQdgjdrVvExxnboGtXF

## Colour

Use token names, never raw hex values. Every token works in light and dark (`data-theme="dark"` on `<html>`).

| Token | Use it for |
|---|---|
| `action` | the main button, one per view, and the chosen option |
| `attention` | fills for what needs attention soon: over 90% of a budget, a contract ending within 60 days |
| `attention-text` | the same meaning in text and icons; `attention` itself is too light for text |
| `problem` | errors, over budget, debit and credit not equal |
| `draft`, `posted` | status dots, always next to the word |
| `notice` | the background of a change that is not saved yet |
| `chart-1`, `chart-2`, `chart-3` | chart series, in this order; here they only tell series apart |

Colour never carries a meaning alone: add a word, a number or a label. `draft` and `chart-3` are too light on white to stand without one.

## Type and numbers

- Archivo: 400 text, 500 labels, 600 headings, 700 key figures. Digits in tables have equal width (`tabular-nums`) and align right.
- UI text is English. Money is `Rp 1.250.000`, with `,00` in journals; dates are `24 Des 2026`, in fields `24/12/2026`.

## Layout

- Grouped sidebar on the left, search and company on top. Under 860px the sidebar becomes a scrolling row.
- White cards with a border and no shadow, 12px apart. Card size follows its content; leave no empty holes.
- Buttons and fields are at least 44px high. Keep the focus outline visible.

## Behaviour

- A screen starts with the work to do.
- Before something is saved or posted, show what it changes: balances, budget, end date.
- Private data stays hidden until someone asks for it.
