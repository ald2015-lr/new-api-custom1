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
import { Info } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { SectionPageLayout } from '@/components/layout'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { useStatus } from '@/hooks/use-status'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { ModelStatusList } from './components/model-status-list'

/** Tells root whether users can open the page now. */
function RootVisibilityBanner() {
  const { t } = useTranslation()
  const { status } = useStatus()
  return (
    // Advisory, not urgent: a note is read in place instead of being
    // announced on load as the Alert's default role='alert' would be.
    <Alert role='note'>
      <Info aria-hidden='true' />
      <AlertDescription>
        {status?.fingerprint_public_status_enabled === true
          ? t('Users can see this page.')
          : t('Only root can see this page now.')}
      </AlertDescription>
    </Alert>
  )
}

export function ModelStatus() {
  const { t } = useTranslation()
  const isRoot = useAuthStore(
    (state) => (state.auth.user?.role ?? ROLE.GUEST) >= ROLE.SUPER_ADMIN
  )

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>{t('Model status')}</SectionPageLayout.Title>
      <SectionPageLayout.Content>
        <div className='space-y-3'>
          <div className='text-muted-foreground space-y-1 text-sm'>
            <p>
              {t('Results of our regular audits of the models on this site.')}
            </p>
            <p>
              {t(
                'Audits compare answers to test questions with those of the official model; they do not inspect every request.'
              )}
            </p>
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
          {isRoot && <RootVisibilityBanner />}
          <ModelStatusList />
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
