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
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { toIntlLocale } from '@/i18n/languages'

import { modelStatusFacts } from '../lib/facts'
import type { PublicModelSummary } from '../types'

type DetailsDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  item: PublicModelSummary | null
}

/** The deep comparison facts of one name. */
export default function DetailsDialog(props: DetailsDialogProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const facts = props.item ? modelStatusFacts(props.item, locale) : []
  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={props.item?.name ?? ''}
      titleClassName='wrap-anywhere'
    >
      <ul className='list-disc space-y-1.5 ps-5 text-sm leading-relaxed'>
        {facts.map((fact) => (
          <li key={fact.key}>{t(fact.key, fact.params)}</li>
        ))}
      </ul>
    </Dialog>
  )
}
