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
import { CopyButton } from '@/components/copy-button'

/**
 * A shell command or config line with a copy button. The shared CodeBlock
 * (ai-elements) loads CodeMirror and a highlighter, which a one-line command
 * does not need; this composes the shared CopyButton with a <pre>.
 */
export function CommandBlock(props: { command: string }) {
  return (
    <div className='bg-muted flex items-start gap-2 rounded-md p-2'>
      <pre className='min-w-0 flex-1 overflow-x-auto font-mono text-xs whitespace-pre-wrap'>
        {props.command}
      </pre>
      <CopyButton value={props.command} className='size-7' />
    </div>
  )
}
