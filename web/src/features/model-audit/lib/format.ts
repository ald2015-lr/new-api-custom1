/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
// Formatters the shared helpers cannot express (capability gaps):
//
// - formatUsd: the fingerprint ledger, caps and reference prices are USD at
//   the reference list price. formatCurrencyUSD (@/lib/format) and
//   formatCurrencyFromUSD / formatBillingCurrencyFromUSD /
//   formatLocalCurrencyAmount (@/lib/currency) convert to the site's
//   display currency or token units, which would print a converted figure
//   next to a "(USD)" input.
// - formatPValue: formatNumber keeps at most two fraction digits, so
//   0.0004 and 0.00002 would both print 0.
//
// Both take an Intl locale from toIntlLocale(i18n.resolvedLanguage ||
// i18n.language), computed at render.

/** A USD amount in the given Intl locale, always in USD. */
export function formatUsd(
  value: number | null | undefined,
  locale: string | undefined
): string {
  if (value == null || !Number.isFinite(value)) return '-'
  const digits = Math.abs(value) > 0 && Math.abs(value) < 0.01 ? 4 : 2
  return new Intl.NumberFormat(locale, {
    style: 'currency',
    currency: 'USD',
    minimumFractionDigits: 2,
    maximumFractionDigits: digits,
  }).format(value)
}

/** A p-value with two significant digits; scientific below 1e-4. */
export function formatPValue(
  value: number | null | undefined,
  locale: string | undefined
): string {
  if (value == null || !Number.isFinite(value)) return '-'
  if (value !== 0 && Math.abs(value) < 1e-4) {
    return new Intl.NumberFormat(locale, {
      notation: 'scientific',
      maximumSignificantDigits: 2,
    }).format(value)
  }
  return new Intl.NumberFormat(locale, {
    maximumSignificantDigits: 2,
  }).format(value)
}
