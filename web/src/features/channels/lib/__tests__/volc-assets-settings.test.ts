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

import en from '@/i18n/locales/en.json'
import zh from '@/i18n/locales/zh.json'

import { CHANNEL_TYPE_VOLC_ASSETS } from '../../constants'
import { channelSchema } from '../../types'
import {
  transformChannelToFormDefaults,
  transformFormDataToCreatePayload,
  transformFormDataToUpdatePayload,
} from '../channel-form'

describe('VolcAssets settings persistence', () => {
  test('round-trips protocol fields and asset permissions without dropping unrelated JSON', () => {
    const channel = channelSchema.parse({
      id: 64,
      name: 'Dramart assets',
      key: '',
      type: CHANNEL_TYPE_VOLC_ASSETS,
      status: 1,
      created_time: 0,
      test_time: 0,
      response_time: 0,
      balance_updated_time: 0,
      other_info: JSON.stringify({
        protocol: 'ark',
        region: 'cn-shanghai',
        project_name: 'project-a',
        backend_id: 'backend-a',
        future_option: 'preserve-me',
      }),
      settings: JSON.stringify({
        allow_asset_update: true,
        allow_asset_delete: false,
        future_setting: 'preserve-me-too',
      }),
    })

    const values = transformChannelToFormDefaults(channel)
    expect(values).toMatchObject({
      protocol: 'ark',
      region: 'cn-shanghai',
      project_name: 'project-a',
      backend_id: 'backend-a',
      allow_asset_update: true,
      allow_asset_delete: false,
    })

    const payloads = [
      transformFormDataToCreatePayload(values).channel,
      transformFormDataToUpdatePayload(values, channel.id),
    ]
    for (const payload of payloads) {
      expect(JSON.parse(payload.other_info as string)).toEqual({
        protocol: 'ark',
        region: 'cn-shanghai',
        project_name: 'project-a',
        backend_id: 'backend-a',
        future_option: 'preserve-me',
      })
      expect(JSON.parse(payload.settings as string)).toMatchObject({
        allow_asset_update: true,
        allow_asset_delete: false,
        future_setting: 'preserve-me-too',
      })
    }
  })

  test('does not serialize VolcAssets-only keys after switching to another channel type', () => {
    const channel = channelSchema.parse({
      id: 64,
      name: 'Dramart assets',
      key: '',
      type: CHANNEL_TYPE_VOLC_ASSETS,
      status: 1,
      created_time: 0,
      test_time: 0,
      response_time: 0,
      balance_updated_time: 0,
      other_info: JSON.stringify({
        protocol: 'dramart',
        region: 'cn-beijing',
        project_name: 'secret-project',
        backend_id: 'secret-backend',
      }),
      settings: JSON.stringify({
        allow_asset_update: true,
        allow_asset_delete: true,
        future_setting: 'preserve-me',
      }),
    })
    const values = {
      ...transformChannelToFormDefaults(channel),
      type: 1,
    }
    const payloads = [
      transformFormDataToCreatePayload(values).channel,
      transformFormDataToUpdatePayload(values, channel.id),
    ]

    for (const payload of payloads) {
      expect(payload).not.toHaveProperty('other_info')
      expect(payload).not.toHaveProperty('protocol')
      expect(payload).not.toHaveProperty('project_name')
      expect(payload).not.toHaveProperty('backend_id')
      expect(payload).not.toHaveProperty('allow_asset_update')
      expect(payload).not.toHaveProperty('allow_asset_delete')
      const settings = JSON.parse(payload.settings as string)
      expect(settings).not.toHaveProperty('allow_asset_update')
      expect(settings).not.toHaveProperty('allow_asset_delete')
      expect(settings.future_setting).toBe('preserve-me')
      expect(JSON.stringify(payload)).not.toContain('secret-project')
      expect(JSON.stringify(payload)).not.toContain('secret-backend')
    }
  })

  test('provides explicit English and Chinese resource entries for the new workflows', () => {
    const requiredKeys = [
      'VolcAssets protocol settings',
      'Configure Ark or Dramart for this channel. These options apply only to VolcAssets.',
      'The VolcAssets API version is fixed for this integration.',
      'Allow asset updates',
      'Allow asset deletion',
      'Volc AK/SK',
      'Use this virtual API key to obtain the complete Volcengine AK/SK. The secret is available only in this dialog.',
      'Loading Volc AK/SK...',
      'Failed to load Volc AK/SK',
      'Failed to load Volc AK/SK. Please try again.',
      'Copy AK',
      'Copy SK',
      'Rotate AK/SK',
      'Failed to rotate Volc AK/SK. Please try again.',
      'Volc AK/SK rotated',
      'Rotate Volc AK/SK?',
      'The current AK/SK will stop working. Copy the new credentials immediately after rotation.',
    ]
    for (const locale of [en, zh]) {
      const resources = locale.translation as Record<string, string>
      for (const key of requiredKeys) {
        expect(resources[key], key).toBeTypeOf('string')
        expect(resources[key], key).not.toBe('')
      }
    }
    const chinese = zh.translation as Record<string, string>
    for (const key of [
      'VolcAssets protocol settings',
      'Allow asset updates',
      'Allow asset deletion',
      'Rotate Volc AK/SK?',
    ]) {
      expect(chinese[key]).not.toBe(key)
    }
  })
})
