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
/** How long the popup cannot be closed, in seconds the page is visible. */
export const NOTICE_POPUP_LOCK_SECONDS = 5

/** localStorage key of this browser's popup acknowledgement record. */
export const NOTICE_POPUP_ACK_STORAGE_KEY = 'newapi:notice-popup:ack'

/** Largest notice image the server accepts, in bytes. */
export const NOTICE_IMAGE_MAX_BYTES = 2 * 1024 * 1024

/** Image types the notice editor uploads. */
export const NOTICE_IMAGE_ACCEPT = 'image/png,image/jpeg,image/gif,image/webp'
