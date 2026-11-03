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
import { describe, expect, test } from 'vitest'

import {
  CHANNEL_PROVIDER_PRESENTATION,
  CHANNEL_TYPE_OPTIONS,
  CHANNEL_TYPES,
  CHANNEL_TYPE_SGLANG,
  CHANNEL_TYPE_VLLM,
  CHANNEL_TYPE_VOLC_ASSETS,
  TYPE_TO_KEY_PROMPT,
} from '../../constants'
import {
  getChannelTypeConfig,
  getChannelTypeHints,
} from '../channel-type-config'

const channelTypeName = (type: number) =>
  CHANNEL_TYPES[type as keyof typeof CHANNEL_TYPES]

describe('VolcAssets channel configuration', () => {
  test('registers type 64 without changing vLLM or SGLang', () => {
    expect(CHANNEL_TYPE_VOLC_ASSETS).toBe(64)
    expect(channelTypeName(CHANNEL_TYPE_VOLC_ASSETS)).toBe('VolcAssets')
    expect(CHANNEL_TYPE_OPTIONS).toContainEqual({
      value: CHANNEL_TYPE_VOLC_ASSETS,
      label: 'VolcAssets',
    })
    expect(CHANNEL_TYPE_VLLM).toBe(62)
    expect(channelTypeName(CHANNEL_TYPE_VLLM)).toBe('vLLM')
    expect(CHANNEL_TYPE_SGLANG).toBe(63)
    expect(channelTypeName(CHANNEL_TYPE_SGLANG)).toBe('SGLang')
  })

  test('describes the Ark and Dramart asset protocols', () => {
    expect(CHANNEL_PROVIDER_PRESENTATION[CHANNEL_TYPE_VOLC_ASSETS]).toEqual({
      descriptionKey: 'Connect to Volcengine Ark and Dramart asset services',
    })
  })

  test('provides credential and protocol-specific base URL hints', () => {
    expect(getChannelTypeConfig(CHANNEL_TYPE_VOLC_ASSETS)).toMatchObject({
      id: CHANNEL_TYPE_VOLC_ASSETS,
      name: 'VolcAssets',
    })
    expect(TYPE_TO_KEY_PROMPT[CHANNEL_TYPE_VOLC_ASSETS]).toBe(
      'Format: Access Key ID|Secret Access Key'
    )
    expect(getChannelTypeHints(CHANNEL_TYPE_VOLC_ASSETS)).toEqual({
      baseUrl:
        'Leave empty to use https://open.volcengineapi.com (Ark) or https://dramart.volcengine-api.com (Dramart)',
      key: 'Format: Access Key ID|Secret Access Key',
    })
  })
})
