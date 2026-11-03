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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { Toaster } from 'sonner'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import type { VolcCredential } from '../../api'
import { apiKeySchema } from '../../types'
import { ApiKeysDialogs } from '../api-keys-dialogs'
import { ApiKeysProvider } from '../api-keys-provider'
import { ApiKeysTable } from '../api-keys-table'
import { VolcCredentialDialog } from '../dialogs/volc-credential-dialog'

const ACCESS_KEY = 'AKLT-test-access-key'
const SECRET_KEY = 'test-secret-key-that-must-not-leak'

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((finish, fail) => {
    resolve = finish
    reject = fail
  })
  return { promise, resolve, reject }
}

function credentialResponse(credential: VolcCredential) {
  return { data: { success: true, data: credential } }
}

const token = apiKeySchema.parse({
  id: 7,
  name: 'production',
  key: 'demo********1234',
  status: 1,
  remain_quota: 0,
  used_quota: 0,
  unlimited_quota: true,
  expired_time: -1,
  created_time: 0,
  accessed_time: 0,
  group: 'default',
  model_limits_enabled: false,
})
const i18n = createInstance()
await i18n.init({
  lng: 'en',
  resources: { en: { translation: {} }, zh: { translation: {} } },
  initAsync: false,
})
const clients: QueryClient[] = []

function KeysPage() {
  return (
    <ApiKeysProvider>
      <ApiKeysTable />
      <ApiKeysDialogs />
      <Toaster />
    </ApiKeysProvider>
  )
}

async function renderCredentialDialog() {
  vi.mocked(api.get).mockImplementation(async (url) => {
    if (url.startsWith('/api/token/')) {
      return {
        data: { success: true, data: { items: [token], total: 1 } },
      }
    }
    return { data: { success: true, data: { default: { ratio: 1 } } } }
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  client.setQueryData(['status'], {})
  clients.push(client)
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const keysRoute = createRoute({
    getParentRoute: () => auth,
    path: 'keys/',
    component: KeysPage,
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([keysRoute])]),
    history: createMemoryHistory({ initialEntries: ['/keys/'] }),
  })
  await router.load()
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </I18nextProvider>
  )
  await screen.findByText(token.name)
  return client
}

async function openCredentialDialog(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole('button', { name: 'Open menu' }))
  await user.click(await screen.findByRole('menuitem', { name: 'Volc AK/SK' }))
  return screen.findByRole('dialog', { name: 'Volc AK/SK' })
}

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  localStorage.clear()
  vi.spyOn(api, 'get').mockResolvedValue({ data: { success: true, data: {} } })
})

afterEach(async () => {
  cleanup()
  await i18n.changeLanguage('en')
  vi.restoreAllMocks()
  localStorage.clear()
  clients.splice(0).forEach((client) => client.clear())
})

test('the real columns path fetches only on demand, copies full credentials, and clears secrets on close', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { access_key: ACCESS_KEY, secret_key: SECRET_KEY },
    },
  })
  const user = userEvent.setup()
  const writeText = vi.fn().mockResolvedValue(undefined)
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText },
  })
  const client = await renderCredentialDialog()

  expect(document.body).not.toHaveTextContent(SECRET_KEY)
  expect(post).not.toHaveBeenCalled()
  const dialog = await openCredentialDialog(user)
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/token/7/volc-key')
  )
  expect(await screen.findByDisplayValue(ACCESS_KEY)).toBeVisible()
  expect(screen.getByDisplayValue(SECRET_KEY)).toBeVisible()
  expect(dialog).toContainElement(screen.getByDisplayValue(SECRET_KEY))

  await user.click(screen.getByRole('button', { name: 'Copy AK' }))
  await waitFor(() => expect(writeText).toHaveBeenCalledWith(ACCESS_KEY))
  await user.click(screen.getByRole('button', { name: 'Copy SK' }))
  await waitFor(() => expect(writeText).toHaveBeenCalledWith(SECRET_KEY))

  expect(JSON.stringify(client.getQueryCache().getAll())).not.toContain(
    SECRET_KEY
  )
  expect(JSON.stringify(localStorage)).not.toContain(SECRET_KEY)
  expect(window.location.href).not.toContain(SECRET_KEY)

  await user.click(within(dialog).getAllByRole('button', { name: 'Close' })[0])
  await waitFor(() => {
    expect(screen.queryByDisplayValue(SECRET_KEY)).not.toBeInTheDocument()
    expect(document.body).not.toHaveTextContent(SECRET_KEY)
  })
  expect(JSON.stringify(client.getQueryCache().getAll())).not.toContain(
    SECRET_KEY
  )
  expect(JSON.stringify(localStorage)).not.toContain(SECRET_KEY)
})

test('rotation requires confirmation, supports cancel, and uses the independent regenerate endpoint', async () => {
  const rotatedAccessKey = 'AKLT-rotated-access-key'
  const rotatedSecretKey = 'rotated-secret-key'
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === '/api/token/7/volc-key/regenerate') {
      return {
        data: {
          success: true,
          data: {
            access_key: rotatedAccessKey,
            secret_key: rotatedSecretKey,
          },
        },
      }
    }
    return {
      data: {
        success: true,
        data: { access_key: ACCESS_KEY, secret_key: SECRET_KEY },
      },
    }
  })
  const user = userEvent.setup()
  const client = await renderCredentialDialog()
  await openCredentialDialog(user)
  expect(await screen.findByDisplayValue(ACCESS_KEY)).toBeVisible()

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  let confirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  expect(post).not.toHaveBeenCalledWith('/api/token/7/volc-key/regenerate')
  await user.click(within(confirmation).getByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(confirmation).not.toBeInTheDocument())
  expect(post).not.toHaveBeenCalledWith('/api/token/7/volc-key/regenerate')
  expect(screen.getByDisplayValue(SECRET_KEY)).toBeVisible()

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  confirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  await user.click(within(confirmation).getByRole('button', { name: 'Rotate' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/token/7/volc-key/regenerate')
  )
  expect(await screen.findByDisplayValue(rotatedAccessKey)).toBeVisible()
  expect(screen.getByDisplayValue(rotatedSecretKey)).toBeVisible()
  expect(screen.queryByDisplayValue(SECRET_KEY)).not.toBeInTheDocument()
  expect(JSON.stringify(client.getQueryCache().getAll())).not.toContain(
    rotatedSecretKey
  )
  expect(JSON.stringify(localStorage)).not.toContain(rotatedSecretKey)
})

test('an interface failure shows an error without secrets and Retry reloads the credential', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockRejectedValueOnce(new Error('Volc service unavailable'))
    .mockResolvedValueOnce({
      data: {
        success: true,
        data: { access_key: ACCESS_KEY, secret_key: SECRET_KEY },
      },
    })
  const user = userEvent.setup()
  await renderCredentialDialog()
  await openCredentialDialog(user)

  expect(await screen.findByText('Volc service unavailable')).toBeVisible()
  expect(screen.queryByDisplayValue(SECRET_KEY)).not.toBeInTheDocument()
  expect(post).toHaveBeenCalledTimes(1)

  await user.click(screen.getByRole('button', { name: 'Retry' }))
  expect(await screen.findByDisplayValue(ACCESS_KEY)).toBeVisible()
  expect(screen.getByDisplayValue(SECRET_KEY)).toBeVisible()
  expect(post).toHaveBeenCalledTimes(2)
  expect(post).toHaveBeenLastCalledWith('/api/token/7/volc-key')
})

test('a deferred rotation blocks close, Escape, duplicate rotation, and stale reloads before reopening with the final credential', async () => {
  const originalCredential = {
    access_key: ACCESS_KEY,
    secret_key: SECRET_KEY,
  }
  const rotatedCredential = {
    access_key: 'AKLT-deferred-rotation',
    secret_key: 'deferred-rotation-secret',
  }
  let currentCredential = originalCredential
  const rotation = deferred<ReturnType<typeof credentialResponse>>()
  const regeneratePath = '/api/token/7/volc-key/regenerate'
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === regeneratePath) return rotation.promise
    return credentialResponse(currentCredential)
  })
  const user = userEvent.setup()
  await renderCredentialDialog()
  const dialog = await openCredentialDialog(user)
  expect(await screen.findByDisplayValue(SECRET_KEY)).toBeVisible()

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  const confirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  const confirmButton = within(confirmation).getByRole('button', {
    name: 'Rotate',
  })
  await user.click(confirmButton)
  await waitFor(() =>
    expect(
      post.mock.calls.filter(([url]) => url === regeneratePath)
    ).toHaveLength(1)
  )

  await user.click(confirmButton)
  expect(
    post.mock.calls.filter(([url]) => url === regeneratePath)
  ).toHaveLength(1)
  await user.keyboard('{Escape}')
  expect(
    screen.getByRole('alertdialog', { name: 'Rotate Volc AK/SK?' })
  ).toBeInTheDocument()
  fireEvent.keyDown(dialog, { key: 'Escape', code: 'Escape' })
  expect(dialog).toBeInTheDocument()
  await user.click(
    within(dialog).getAllByRole('button', {
      name: 'Close',
      hidden: true,
    })[0]
  )
  expect(dialog).toBeInTheDocument()
  expect(
    post.mock.calls.filter(([url]) => url === '/api/token/7/volc-key')
  ).toHaveLength(1)

  currentCredential = rotatedCredential
  await act(async () => {
    rotation.resolve(credentialResponse(rotatedCredential))
    await rotation.promise
  })
  expect(
    await screen.findByDisplayValue(rotatedCredential.secret_key)
  ).toBeVisible()
  expect(screen.queryByDisplayValue(SECRET_KEY)).not.toBeInTheDocument()
  expect(
    screen.queryByRole('alertdialog', { name: 'Rotate Volc AK/SK?' })
  ).not.toBeInTheDocument()

  await user.click(within(dialog).getAllByRole('button', { name: 'Close' })[0])
  await waitFor(() =>
    expect(
      screen.queryByRole('dialog', { name: 'Volc AK/SK' })
    ).not.toBeInTheDocument()
  )
  await openCredentialDialog(user)
  expect(
    await screen.findByDisplayValue(rotatedCredential.secret_key)
  ).toBeVisible()
  expect(screen.queryByDisplayValue(SECRET_KEY)).not.toBeInTheDocument()
})

test('consecutive rotations remove stale secrets, permit retry after failure, and show only the latest response', async () => {
  const firstRotation = {
    access_key: 'AKLT-first-rotation',
    secret_key: 'first-rotation-secret',
  }
  const retryRotation = {
    access_key: 'AKLT-retry-rotation',
    secret_key: 'retry-rotation-secret',
  }
  const regeneratePath = '/api/token/7/volc-key/regenerate'
  let rotationCount = 0
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === regeneratePath) {
      rotationCount += 1
      if (rotationCount === 2) throw new Error('rotation failed')
      return credentialResponse(
        rotationCount === 1 ? firstRotation : retryRotation
      )
    }
    return credentialResponse({
      access_key: ACCESS_KEY,
      secret_key: SECRET_KEY,
    })
  })
  const user = userEvent.setup()
  await renderCredentialDialog()
  await openCredentialDialog(user)
  expect(await screen.findByDisplayValue(SECRET_KEY)).toBeVisible()

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  let confirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  await user.click(within(confirmation).getByRole('button', { name: 'Rotate' }))
  expect(
    await screen.findByDisplayValue(firstRotation.secret_key)
  ).toBeVisible()
  expect(screen.queryByDisplayValue(SECRET_KEY)).not.toBeInTheDocument()

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  confirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  await user.click(within(confirmation).getByRole('button', { name: 'Rotate' }))
  expect(await screen.findByText('rotation failed')).toBeVisible()
  expect(
    screen.queryByDisplayValue(firstRotation.secret_key)
  ).not.toBeInTheDocument()
  expect(screen.queryByDisplayValue(SECRET_KEY)).not.toBeInTheDocument()

  const retry = within(confirmation).getByRole('button', { name: 'Rotate' })
  await waitFor(() => expect(retry).toBeEnabled())
  await user.click(retry)
  expect(
    await screen.findByDisplayValue(retryRotation.secret_key)
  ).toBeVisible()
  expect(
    screen.queryByDisplayValue(firstRotation.secret_key)
  ).not.toBeInTheDocument()
  expect(rotationCount).toBe(3)
  expect(
    post.mock.calls.filter(([url]) => url === regeneratePath)
  ).toHaveLength(3)
})

test('a load started before rotation cannot overwrite the rotation response when it resolves late', async () => {
  const staleCredential = {
    access_key: 'AKLT-stale-load',
    secret_key: 'stale-load-secret',
  }
  const rotatedCredential = {
    access_key: 'AKLT-current-rotation',
    secret_key: 'current-rotation-secret',
  }
  const staleLoad = deferred<ReturnType<typeof credentialResponse>>()
  const rotation = deferred<ReturnType<typeof credentialResponse>>()
  vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === '/api/token/7/volc-key') {
      return credentialResponse({
        access_key: ACCESS_KEY,
        secret_key: SECRET_KEY,
      })
    }
    if (url === '/api/token/7/volc-key/regenerate') return rotation.promise
    if (url === '/api/token/8/volc-key') return staleLoad.promise
    throw new Error(`Unexpected POST ${url}`)
  })
  const user = userEvent.setup()
  const onOpenChange = vi.fn()
  const dialog = (tokenId: number) => (
    <I18nextProvider i18n={i18n}>
      <VolcCredentialDialog
        open
        onOpenChange={onOpenChange}
        tokenId={tokenId}
      />
      <Toaster />
    </I18nextProvider>
  )
  const view = render(dialog(7))
  expect(await screen.findByDisplayValue(SECRET_KEY)).toBeVisible()

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  const staleConfirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  view.rerender(dialog(8))
  await waitFor(() =>
    expect(api.post).toHaveBeenCalledWith('/api/token/8/volc-key')
  )
  await waitFor(() => expect(staleConfirmation).not.toBeInTheDocument())

  view.rerender(dialog(7))
  expect(await screen.findByDisplayValue(SECRET_KEY)).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  const confirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  await user.click(within(confirmation).getByRole('button', { name: 'Rotate' }))
  await waitFor(() =>
    expect(api.post).toHaveBeenCalledWith('/api/token/7/volc-key/regenerate')
  )

  await act(async () => {
    rotation.resolve(credentialResponse(rotatedCredential))
    await rotation.promise
  })
  expect(
    await screen.findByDisplayValue(rotatedCredential.secret_key)
  ).toBeVisible()

  await act(async () => {
    staleLoad.resolve(credentialResponse(staleCredential))
    await staleLoad.promise
  })
  expect(screen.getByDisplayValue(rotatedCredential.secret_key)).toBeVisible()
  expect(
    screen.queryByDisplayValue(staleCredential.secret_key)
  ).not.toBeInTheDocument()
})

test('switching tokens during a deferred rotation isolates the new token and late old responses', async () => {
  const oldRotatedCredential = {
    access_key: 'AKLT-old-rotation',
    secret_key: 'old-rotation-secret',
  }
  const token8Credential = {
    access_key: 'AKLT-token-8',
    secret_key: 'token-8-secret',
  }
  const token8RotatedCredential = {
    access_key: 'AKLT-token-8-rotated',
    secret_key: 'token-8-rotated-secret',
  }
  const oldRotation = deferred<ReturnType<typeof credentialResponse>>()
  const token8Rotation = deferred<ReturnType<typeof credentialResponse>>()
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === '/api/token/7/volc-key') {
      return credentialResponse({
        access_key: ACCESS_KEY,
        secret_key: SECRET_KEY,
      })
    }
    if (url === '/api/token/7/volc-key/regenerate') {
      return oldRotation.promise
    }
    if (url === '/api/token/8/volc-key') {
      return credentialResponse(token8Credential)
    }
    if (url === '/api/token/8/volc-key/regenerate') {
      return token8Rotation.promise
    }
    throw new Error(`Unexpected POST ${url}`)
  })
  const user = userEvent.setup()
  const onOpenChange = vi.fn()
  const dialog = (tokenId: number) => (
    <I18nextProvider i18n={i18n}>
      <VolcCredentialDialog
        open
        onOpenChange={onOpenChange}
        tokenId={tokenId}
      />
      <Toaster />
    </I18nextProvider>
  )
  const view = render(dialog(7))
  expect(await screen.findByDisplayValue(SECRET_KEY)).toBeVisible()
  const mainDialog = screen.getByRole('dialog', { name: 'Volc AK/SK' })

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  const oldConfirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  await user.click(
    within(oldConfirmation).getByRole('button', { name: 'Rotate' })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/token/7/volc-key/regenerate')
  )
  expect(
    within(mainDialog).getAllByRole('button', {
      name: 'Close',
      hidden: true,
    })[0]
  ).toBeDisabled()

  view.rerender(dialog(8))
  expect(
    await screen.findByDisplayValue(token8Credential.secret_key)
  ).toBeVisible()
  expect(screen.queryByDisplayValue(SECRET_KEY)).not.toBeInTheDocument()
  expect(
    screen.queryByRole('alertdialog', { name: 'Rotate Volc AK/SK?' })
  ).not.toBeInTheDocument()
  expect(
    within(mainDialog).getAllByRole('button', {
      name: 'Close',
      hidden: true,
    })[0]
  ).toBeEnabled()

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  const token8Confirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  await user.click(
    within(token8Confirmation).getByRole('button', { name: 'Rotate' })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/token/8/volc-key/regenerate')
  )
  expect(
    within(mainDialog).getAllByRole('button', {
      name: 'Close',
      hidden: true,
    })[0]
  ).toBeDisabled()

  await act(async () => {
    oldRotation.resolve(credentialResponse(oldRotatedCredential))
    await oldRotation.promise
  })
  expect(
    within(mainDialog).getAllByRole('button', {
      name: 'Close',
      hidden: true,
    })[0]
  ).toBeDisabled()
  expect(
    screen.queryByDisplayValue(oldRotatedCredential.secret_key)
  ).not.toBeInTheDocument()

  await act(async () => {
    token8Rotation.resolve(credentialResponse(token8RotatedCredential))
    await token8Rotation.promise
  })
  expect(
    await screen.findByDisplayValue(token8RotatedCredential.secret_key)
  ).toBeVisible()
  expect(
    screen.queryByDisplayValue(oldRotatedCredential.secret_key)
  ).not.toBeInTheDocument()
  const closeButton = within(mainDialog).getAllByRole('button', {
    name: 'Close',
    hidden: true,
  })[0]
  expect(closeButton).toBeEnabled()
  await user.click(closeButton)
  expect(onOpenChange).toHaveBeenCalledWith(false)
})

test('continuous token switches ignore stale rotation failures and superseded loads', async () => {
  const token8Credential = {
    access_key: 'AKLT-stale-token-8',
    secret_key: 'stale-token-8-secret',
  }
  const token9Credential = {
    access_key: 'AKLT-token-9',
    secret_key: 'token-9-secret',
  }
  const oldRotation = deferred<ReturnType<typeof credentialResponse>>()
  const token8Load = deferred<ReturnType<typeof credentialResponse>>()
  vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === '/api/token/7/volc-key') {
      return credentialResponse({
        access_key: ACCESS_KEY,
        secret_key: SECRET_KEY,
      })
    }
    if (url === '/api/token/7/volc-key/regenerate') {
      return oldRotation.promise
    }
    if (url === '/api/token/8/volc-key') return token8Load.promise
    if (url === '/api/token/9/volc-key') {
      return credentialResponse(token9Credential)
    }
    throw new Error(`Unexpected POST ${url}`)
  })
  const user = userEvent.setup()
  const dialog = (tokenId: number) => (
    <I18nextProvider i18n={i18n}>
      <VolcCredentialDialog open onOpenChange={vi.fn()} tokenId={tokenId} />
      <Toaster />
    </I18nextProvider>
  )
  const view = render(dialog(7))
  expect(await screen.findByDisplayValue(SECRET_KEY)).toBeVisible()

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  const confirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  await user.click(within(confirmation).getByRole('button', { name: 'Rotate' }))
  await waitFor(() =>
    expect(api.post).toHaveBeenCalledWith('/api/token/7/volc-key/regenerate')
  )

  view.rerender(dialog(8))
  await waitFor(() =>
    expect(api.post).toHaveBeenCalledWith('/api/token/8/volc-key')
  )
  view.rerender(dialog(9))
  expect(
    await screen.findByDisplayValue(token9Credential.secret_key)
  ).toBeVisible()
  const mainDialog = screen.getByRole('dialog', { name: 'Volc AK/SK' })
  const closeButton = within(mainDialog).getAllByRole('button', {
    name: 'Close',
    hidden: true,
  })[0]
  expect(closeButton).toBeEnabled()

  await act(async () => {
    oldRotation.reject(new Error('stale token 7 rotation failed'))
    await oldRotation.promise.catch(() => undefined)
  })
  expect(screen.getByDisplayValue(token9Credential.secret_key)).toBeVisible()
  expect(screen.queryByText('stale token 7 rotation failed')).toBeNull()
  expect(closeButton).toBeEnabled()

  await act(async () => {
    token8Load.resolve(credentialResponse(token8Credential))
    await token8Load.promise
  })
  expect(screen.getByDisplayValue(token9Credential.secret_key)).toBeVisible()
  expect(
    screen.queryByDisplayValue(token8Credential.secret_key)
  ).not.toBeInTheDocument()
  expect(closeButton).toBeEnabled()
})

test('language changes during a deferred rotation preserve locks and show only the rotated credential', async () => {
  const rotatedCredential = {
    access_key: 'AKLT-language-rotation',
    secret_key: 'language-rotation-secret',
  }
  const loadPath = '/api/token/7/volc-key'
  const regeneratePath = '/api/token/7/volc-key/regenerate'
  const rotation = deferred<ReturnType<typeof credentialResponse>>()
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === loadPath) {
      return credentialResponse({
        access_key: ACCESS_KEY,
        secret_key: SECRET_KEY,
      })
    }
    if (url === regeneratePath) return rotation.promise
    throw new Error(`Unexpected POST ${url}`)
  })
  const user = userEvent.setup()
  const onOpenChange = vi.fn()
  const renderDialog = () => (
    <I18nextProvider i18n={i18n}>
      <VolcCredentialDialog open onOpenChange={onOpenChange} tokenId={7} />
      <Toaster />
    </I18nextProvider>
  )
  const view = render(renderDialog())
  expect(await screen.findByDisplayValue(SECRET_KEY)).toBeVisible()
  const mainDialog = screen.getByRole('dialog', { name: 'Volc AK/SK' })
  const getCloseButton = () =>
    within(mainDialog).getAllByRole('button', {
      name: 'Close',
      hidden: true,
    })[0]

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  const confirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  await user.click(within(confirmation).getByRole('button', { name: 'Rotate' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/token/7/volc-key/regenerate')
  )
  expect(getCloseButton()).toBeDisabled()

  await act(async () => {
    await i18n.changeLanguage('zh')
  })
  view.rerender(renderDialog())

  expect(post.mock.calls.filter(([url]) => url === loadPath)).toHaveLength(1)
  expect(
    post.mock.calls.filter(([url]) => url === regeneratePath)
  ).toHaveLength(1)
  expect(getCloseButton()).toBeDisabled()
  expect(onOpenChange).not.toHaveBeenCalled()
  const lockedConfirmation = screen.getByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  const lockedRotate = within(lockedConfirmation).getByRole('button', {
    name: 'Rotate',
  })
  expect(lockedRotate).toBeDisabled()
  fireEvent.click(lockedRotate)
  fireEvent.click(getCloseButton())
  expect(
    post.mock.calls.filter(([url]) => url === regeneratePath)
  ).toHaveLength(1)
  expect(onOpenChange).not.toHaveBeenCalled()

  await act(async () => {
    rotation.resolve(credentialResponse(rotatedCredential))
    await rotation.promise
  })
  expect(
    await screen.findByDisplayValue(rotatedCredential.secret_key)
  ).toBeVisible()
  expect(screen.queryByDisplayValue(SECRET_KEY)).not.toBeInTheDocument()
  expect(
    screen.queryByRole('alertdialog', { name: 'Rotate Volc AK/SK?' })
  ).not.toBeInTheDocument()
  expect(getCloseButton()).toBeEnabled()
  expect(post.mock.calls.filter(([url]) => url === loadPath)).toHaveLength(1)
  expect(
    post.mock.calls.filter(([url]) => url === regeneratePath)
  ).toHaveLength(1)
})

test('a rotation rejection after a language change reports the error and releases only the current lock', async () => {
  const loadPath = '/api/token/7/volc-key'
  const regeneratePath = '/api/token/7/volc-key/regenerate'
  const rotation = deferred<ReturnType<typeof credentialResponse>>()
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === loadPath) {
      return credentialResponse({
        access_key: ACCESS_KEY,
        secret_key: SECRET_KEY,
      })
    }
    if (url === regeneratePath) return rotation.promise
    throw new Error(`Unexpected POST ${url}`)
  })
  const user = userEvent.setup()
  const onOpenChange = vi.fn()
  const renderDialog = () => (
    <I18nextProvider i18n={i18n}>
      <VolcCredentialDialog open onOpenChange={onOpenChange} tokenId={7} />
      <Toaster />
    </I18nextProvider>
  )
  const view = render(renderDialog())
  expect(await screen.findByDisplayValue(SECRET_KEY)).toBeVisible()
  const mainDialog = screen.getByRole('dialog', { name: 'Volc AK/SK' })

  await user.click(screen.getByRole('button', { name: 'Rotate AK/SK' }))
  const confirmation = await screen.findByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  await user.click(within(confirmation).getByRole('button', { name: 'Rotate' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/token/7/volc-key/regenerate')
  )

  await act(async () => {
    await i18n.changeLanguage('zh')
  })
  view.rerender(renderDialog())
  await act(async () => {
    rotation.reject(new Error('language switch rotation failed'))
    await rotation.promise.catch(() => undefined)
  })

  expect(
    await screen.findByText('language switch rotation failed')
  ).toBeVisible()
  expect(screen.queryByDisplayValue(SECRET_KEY)).not.toBeInTheDocument()
  expect(post.mock.calls.filter(([url]) => url === loadPath)).toHaveLength(1)
  expect(
    post.mock.calls.filter(([url]) => url === regeneratePath)
  ).toHaveLength(1)
  const currentConfirmation = screen.getByRole('alertdialog', {
    name: 'Rotate Volc AK/SK?',
  })
  expect(
    within(currentConfirmation).getByRole('button', { name: 'Rotate' })
  ).toBeEnabled()
  const closeButton = within(mainDialog).getAllByRole('button', {
    name: 'Close',
    hidden: true,
  })[0]
  expect(closeButton).toBeEnabled()
  await user.click(closeButton)
  expect(onOpenChange).toHaveBeenCalledWith(false)
})
