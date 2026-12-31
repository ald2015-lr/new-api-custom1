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
import { expect, it } from 'vitest'

import { buildDiscordOAuthUrl, buildOIDCOAuthUrl } from '../oauth'

// RFC 6749 section 3.3: scope is a list of space-delimited values.
it.each([
  ['Discord', buildDiscordOAuthUrl('client', 'state'), 'identify openid'],
  [
    'OIDC',
    buildOIDCOAuthUrl('https://idp.example/authorize', 'client', 'state'),
    'openid profile email',
  ],
])('%s asks for each scope separated by a space', (_name, url, scope) => {
  const query = new URL(url).searchParams

  expect(query.get('scope')).toBe(scope)
  expect(query.get('state')).toBe('state')
})
