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
/** The parts of an rspack compilation that localeChunkUrls reads. */
export interface CompilationLike {
  readonly namedChunks: ReadonlyMap<
    string,
    { readonly files: ReadonlySet<string> }
  >
}

/** See locale-preload.mjs. */
export function localePreloadScript(
  files: Record<string, string>,
  supported: readonly string[],
  storageKey: string
): string

/** See locale-preload.mjs. */
export function localeChunkUrls(
  compilation: CompilationLike,
  codes: readonly string[],
  assetPrefix: string
): Record<string, string>
