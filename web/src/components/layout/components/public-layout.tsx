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
import { useBannerNotice } from '@/hooks/use-banner-notice'
import { cn } from '@/lib/utils'

import type { TopNavLink } from '../types'
import { PublicHeader, type PublicHeaderProps } from './public-header'
import { SiteBanner } from './site-banner'

type PublicLayoutProps = {
  children: React.ReactNode
  showMainContainer?: boolean
  /**
   * The children are the administrator's own page (HTML or an iframe), which
   * starts at the very top of the window, behind the header. With a banner
   * notice it starts below the banner instead, so nothing of it is covered.
   * An element that fills the window subtracts `--site-banner-offset`, the
   * distance it is moved down.
   */
  customPage?: boolean
  navContent?: React.ReactNode
  headerProps?: Omit<PublicHeaderProps, 'navContent'>
  navLinks?: TopNavLink[]
  showThemeSwitch?: boolean
  showAuthButtons?: boolean
  showNotifications?: boolean
  logo?: React.ReactNode
  siteName?: string
}

export function PublicLayout(props: PublicLayoutProps) {
  const banner = useBannerNotice()

  return (
    <div
      className={cn(
        'bg-background text-foreground relative min-h-svh overflow-x-clip',
        banner &&
          props.customPage &&
          '[--site-banner-offset:calc(var(--spacing)*16+var(--site-banner-height))]'
      )}
    >
      <PublicHeader
        navContent={props.navContent}
        navLinks={props.navLinks}
        showThemeSwitch={props.showThemeSwitch}
        showAuthButtons={props.showAuthButtons}
        showNotifications={props.showNotifications}
        logo={props.logo}
        siteName={props.siteName}
        {...props.headerProps}
      />

      {/* Right below the fixed header (h-16). The app's own pages leave the
          header's height free at their top, so they move down by the banner's
          height only. The background covers that free space, where a page's
          own backdrop would otherwise start in the middle of the header. */}
      {banner ? (
        <div
          className={cn(
            'bg-background relative z-20 pt-16',
            !props.customPage && '-mb-16'
          )}
        >
          <SiteBanner
            text={banner}
            contentClassName='mx-auto max-w-7xl px-6 md:px-8'
          />
        </div>
      ) : null}

      {props.showMainContainer !== false ? (
        <main className='container px-4 py-6 pt-20 md:px-4'>
          {props.children}
        </main>
      ) : (
        props.children
      )}
    </div>
  )
}
