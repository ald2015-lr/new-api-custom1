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
import { ChevronDown, Info } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'

type PageIntroProps = {
  /** Phone layout: the method text folds away. */
  compact: boolean
  /** Some card carries the "Deep comparison" tag (deep on, not a relay line). */
  anyDeepTag: boolean
  /** Title of the verify section, when the intro links to it. */
  verifyLinkLabel?: string
  onShowVerify?: () => void
}

/**
 * What the page is, what a quick check and a deep comparison do, and the
 * quick check's limitation, stated once for the whole page.
 */
export function PageIntro(props: PageIntroProps) {
  const { t } = useTranslation()
  const method = (
    <div className='space-y-2'>
      <p>
        {t(
          'The quick check needs no official key: it looks at traits such as how text is split into tokens and which model the upstream reports, to tell which vendor a model comes from and, for some models, which generation.'
        )}
      </p>
      {props.anyDeepTag && (
        <p>
          {t(
            'Models marked "Deep comparison" are also asked the same questions as the official model, and their answers are compared item by item.'
          )}
        </p>
      )}
      <div className='text-muted-foreground space-y-1 text-xs sm:text-sm'>
        <p>
          {t(
            'Each model is audited through one user group; requests through other groups may be served by other channels.'
          )}
        </p>
        <p>
          {t(
            'This page refreshes every minute; audits run on a schedule. Dates are in UTC.'
          )}
        </p>
      </div>
    </div>
  )

  return (
    <div className='bg-primary/5 space-y-2 rounded-xl p-4 text-sm leading-relaxed sm:p-6 sm:text-[0.9375rem]'>
      <p className='text-base font-semibold sm:text-lg'>
        {t(
          'We regularly call the models below the way an ordinary user does, and check that each one is the model it claims to be.'
        )}
      </p>
      <p className='text-muted-foreground flex gap-2'>
        <Info aria-hidden='true' className='mt-0.5 size-4 shrink-0' />
        <span>
          {t(
            'A quick check cannot tell close models of one vendor apart: different sizes of one generation (for example a Haiku served as an Opus) look the same, and for some families neighbouring generations do too.'
          )}
        </span>
      </p>
      {props.compact ? (
        <Collapsible>
          <CollapsibleTrigger
            render={
              <Button
                type='button'
                variant='link'
                className='group h-auto gap-1 px-0 py-0 text-sky-700 underline underline-offset-2 dark:text-sky-300'
              />
            }
          >
            {t('How the checks work')}
            <ChevronDown
              aria-hidden='true'
              className='size-4 transition-transform group-data-[panel-open]:rotate-180'
            />
          </CollapsibleTrigger>
          <CollapsibleContent className='pt-2'>{method}</CollapsibleContent>
        </Collapsible>
      ) : (
        method
      )}
      {props.verifyLinkLabel && props.onShowVerify && (
        <Button
          type='button'
          variant='link'
          className='h-auto px-0 py-0 text-sky-700 underline underline-offset-2 dark:text-sky-300'
          onClick={props.onShowVerify}
        >
          {props.verifyLinkLabel}
        </Button>
      )}
    </div>
  )
}
