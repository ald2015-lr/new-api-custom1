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
import { ChevronDown } from 'lucide-react'
import type { ReactNode, Ref } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { TitledCard } from '@/components/ui/titled-card'

import { verifyTitleKey } from '../lib/view-model'

type VerifySectionProps = {
  /** The public transparency log is open. */
  publicLog: boolean
  logAnchored: boolean
  /** Some listed name has deep comparison on. */
  anyDeep: boolean
  /** Rendered closed under the intro (long lists) instead of open below. */
  collapsible: boolean
  open: boolean
  onOpenChange: (open: boolean) => void
  ref?: Ref<HTMLElement>
}

function LogAddress(props: { label: string; url: string }) {
  const { t } = useTranslation()
  return (
    <div className='flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1'>
      <span className='text-muted-foreground text-xs sm:text-sm'>
        {props.label}
      </span>
      <code className='bg-muted min-w-0 rounded px-1.5 py-0.5 text-xs break-all'>
        {props.url}
      </code>
      <CopyButton
        value={props.url}
        size='icon'
        className='size-7'
        aria-label={`${t('Copy')} ${props.label}`}
      />
    </div>
  )
}

/**
 * How a reader can check the page. It lists only what is true on this
 * install: the log lines appear only while the public log is open, the
 * anchor sentence only when anchors exist.
 */
export function VerifySection(props: VerifySectionProps) {
  const { t } = useTranslation()
  const title = t(verifyTitleKey(props.publicLog, props.anyDeep))
  const origin = typeof window === 'undefined' ? '' : window.location.origin
  const lines: { key: string; content: ReactNode }[] = [
    {
      key: 'account',
      content: t(
        "Checks use an ordinary account and an ordinary token and go through the site's normal relay and billing (each model through one fixed user group)."
      ),
    },
    {
      key: 'two-step',
      content: t(
        'One quick-check finding never decides: the model is marked pending review and checked again at least 20 hours later, on another day. Only the same finding on two days counts as a mismatch; a passing check clears a pending review.'
      ),
    },
  ]
  if (props.publicLog && props.anyDeep) {
    lines.push(
      {
        key: 'deep-log',
        content: props.logAnchored
          ? t(
              'Every deep comparison result is written to a public log that is signed regularly and anchored to the Rekor public log and Bitcoin timestamps.'
            )
          : t(
              'Every deep comparison result is written to a public log that is signed regularly.'
            ),
      },
      {
        key: 'methods',
        content: t(
          'The methods and decision rules of deep comparison are written to the log before they are used; changing them takes a new version, never a silent edit.'
        ),
      }
    )
  }
  if (props.publicLog) {
    lines.push(
      {
        key: 'read-log',
        content: (
          <div className='space-y-2'>
            <p>
              {t(
                'The log can be read by anyone: download every record, the signed checkpoints and the anchors, and check that nothing was deleted or changed.'
              )}
            </p>
            <LogAddress
              label={t('Latest checkpoint')}
              url={`${origin}/api/fingerprints/log/checkpoint`}
            />
            <LogAddress
              label={t('Public keys')}
              url={`${origin}/api/fingerprints/log/pubkeys`}
            />
          </div>
        ),
      },
      {
        key: 'quick-not-logged',
        content: t('Quick-check results are not written to the public log.'),
      }
    )
  } else {
    lines.push({
      key: 'self-recorded',
      content: t(
        'Check results are recorded by this site itself; no third party can check them independently yet.'
      ),
    })
  }
  const list = (
    <ol className='list-decimal space-y-2 ps-5 text-sm leading-relaxed'>
      {lines.map((line) => (
        <li key={line.key}>{line.content}</li>
      ))}
    </ol>
  )

  if (props.collapsible) {
    return (
      <section
        ref={props.ref}
        tabIndex={-1}
        className='bg-card [scroll-margin-top:var(--model-status-bar-h,0px)] rounded-xl border outline-none'
      >
        <Collapsible open={props.open} onOpenChange={props.onOpenChange}>
          <h3 className='text-base font-semibold'>
            <CollapsibleTrigger className='group focus-visible:ring-ring/50 flex w-full items-center justify-between gap-2 rounded-xl p-4 text-start outline-none focus-visible:ring-3 sm:px-5'>
              {title}
              <ChevronDown
                aria-hidden='true'
                className='size-4 shrink-0 transition-transform group-data-[panel-open]:rotate-180'
              />
            </CollapsibleTrigger>
          </h3>
          <CollapsibleContent className='px-4 pb-4 sm:px-5 sm:pb-5'>
            {list}
          </CollapsibleContent>
        </Collapsible>
      </section>
    )
  }

  return (
    <section
      ref={props.ref}
      tabIndex={-1}
      className='[scroll-margin-top:var(--model-status-bar-h,0px)] outline-none'
    >
      <TitledCard
        disableHoverEffect
        title={<h3>{title}</h3>}
        titleClassName='text-base sm:text-lg'
      >
        {list}
      </TitledCard>
    </section>
  )
}
