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
import { describe, expect, it } from 'vitest'

import contract from '../../../../../pkg/billingexpr/testdata/frontend_simulation.json'
import type { ModelPricingEntry } from '../api'
import {
  copiedModelPrice,
  expressionPrice,
  planBatchPricing,
  tokenPriceExpression,
  type BatchPriceEdit,
  type BatchPricingContext,
} from '../batch-pricing'
import type { PricingValues } from '../pricing'

// Expressions of these cases also run in the Go billing engine
// (TestFrontendSimulationContract), which checks what they charge.
function contractExpression(name: string): string {
  const found = contract.find((entry) => entry.name === `batch: ${name}`)
  if (!found) throw new Error(`No contract case named ${name}`)
  return found.expression
}

function entry(
  name: string,
  fields: Partial<ModelPricingEntry> = {}
): [string, ModelPricingEntry] {
  return [
    name,
    {
      model_name: name,
      version: 'v',
      configured: {},
      effective: {},
      ...fields,
    },
  ]
}

function context(
  saved: Record<string, PricingValues>,
  fields: Partial<BatchPricingContext> = {}
): BatchPricingContext {
  const prices = new Map(Object.entries(saved))
  return {
    saved: prices,
    draft: prices,
    entries: new Map(
      Object.entries(saved).map(([name, configured]) =>
        entry(name, { configured, effective: configured })
      )
    ),
    taskModels: new Set(),
    novelAIPricing: false,
    ...fields,
  }
}

const plan = (
  name: string,
  edit: BatchPriceEdit,
  prices: BatchPricingContext
) => planBatchPricing([[name, edit]], prices)

const TOKEN_EDIT: BatchPriceEdit = { kind: 'token', input: 3, output: 15 }
const TIERED =
  'len <= 200000 ? tier("short", p * 3 + c * 15) : tier("long", p * 6 + c * 22.5)'

describe('tokenPriceExpression', () => {
  it.each([
    [
      'one token price for many models',
      { input: 3, output: 15, cacheRead: 0.3, cacheWrite: 3.75 },
    ],
    [
      'free cache reads and an empty cache write price',
      { input: 3, output: 15, cacheRead: 0 },
    ],
    ['tiny prices stay above zero', { input: 1.5e-7, output: 6e-7 }],
  ])('writes what the billing engine is tested with: %s', (name, prices) => {
    expect(tokenPriceExpression(prices)).toBe(contractExpression(name))
  })

  it('refuses a price the engine cannot charge', () => {
    expect(tokenPriceExpression({ input: -1, output: 2 })).toBeNull()
    expect(tokenPriceExpression({ input: Number.NaN, output: 2 })).toBeNull()
  })
})

describe('the same price for many models', () => {
  it('replaces old ratios with an expression and keeps nothing of them', () => {
    const result = plan(
      'chat',
      TOKEN_EDIT,
      context({ chat: { ModelRatio: 1, CompletionRatio: 4 } })
    )
    expect(result.changes.get('chat')).toEqual({
      'billing_setting.billing_mode': 'tiered_expr',
      'billing_setting.billing_expr': 'tier("base", p * 3 + c * 15)',
    })
  })

  it('writes a per-call price as the single editor does', () => {
    const result = plan(
      'image',
      { kind: 'request', price: 0 },
      context({ image: { ModelPrice: 0.04 } })
    )
    expect(result.changes.get('image')).toEqual({
      'billing_setting.billing_mode': 'ratio',
      ModelPrice: 0,
    })
  })

  it('prices a model that has no price yet', () => {
    const result = plan('new', TOKEN_EDIT, context({}))
    expect([...result.changes.keys()]).toEqual(['new'])
    expect(result.notices).toEqual({})
  })

  it('reports a model whose draft already has the price as unchanged', () => {
    const price = expressionPrice('tier("base", p * 3 + c * 15)')
    const result = plan(
      'chat',
      TOKEN_EDIT,
      context({ chat: { ...price, ModelRatio: 1 } })
    )
    expect(result.unchanged).toEqual(['chat'])
    expect(result.changes.size).toBe(0)
  })
})

describe('multiplying the saved price', () => {
  const multiply = (saved: PricingValues, factor = 1.1) =>
    plan('m', { kind: 'multiply', factor }, context({ m: saved }))

  it('scales the base ratio, which the other token ratios follow', () => {
    const saved = { ModelRatio: 1.5, CompletionRatio: 5, CacheRatio: 0.1 }
    expect(multiply(saved).changes.get('m')).toEqual({
      ...saved,
      ModelRatio: 1.65,
    })
  })

  it('scales a per-call price', () => {
    expect(multiply({ ModelPrice: 0.04 }).changes.get('m')).toEqual({
      ModelPrice: 0.044,
    })
  })

  it.each([
    [
      'a factor keeps tiers and request rules',
      '(len <= 200000 ? tier("short", p * 3 + c * 15 + cr * 0) : tier("long", p * 6 + c * 22.5 + cr * 0)) * (param("service_tier") == "fast" ? 2 : 1)',
    ],
    [
      'a factor on a per-call price for each image',
      'tier("image", fixed(0.04)) * image_count',
    ],
  ])('writes what the billing engine is tested with: %s', (name, saved) => {
    const changed = multiply(expressionPrice(saved)).changes.get('m')
    expect(changed?.['billing_setting.billing_expr']).toBe(
      contractExpression(name)
    )
  })

  it('keeps time tiers and their conditions', () => {
    const expression =
      'hour("Asia/Shanghai") >= 9 ? tier("peak", p * 0.3 + c * 1.2) : tier("off", p * 0.15 + c * 0.6)'
    const result = multiply(expressionPrice(expression), 2)
    expect(result.changes.get('m')?.['billing_setting.billing_expr']).toBe(
      'hour("Asia/Shanghai") >= 9 ? tier("peak", p * 0.6 + c * 2.4) : tier("off", p * 0.3 + c * 1.2)'
    )
    expect(result.notices.rulesLost).toBeUndefined()
  })

  it.each([
    [3, 1.1, 3.3],
    [0.1, 3, 0.3],
    [2.345678, 1.1, 2.5802458],
    [1, 1 / 3, 0.333333333333333],
    [1e-9, 0.001, 1e-12],
    [1e-13, 0.5, 5e-14],
    [0, 1.1, 0],
  ])(
    'turns %d × %d into a price without float noise or lost digits',
    (price, factor, expected) => {
      const result = plan(
        'm',
        { kind: 'multiply', factor },
        context({ m: { ModelPrice: price } })
      )
      const next = result.changes.get('m')?.ModelPrice ?? price
      expect(next).toBe(expected)
    }
  )

  it('starts from the saved price again when it is applied twice', () => {
    const saved = { ModelPrice: 1 }
    const once = multiply(saved).changes.get('m') ?? {}
    const again = plan(
      'm',
      { kind: 'multiply', factor: 1.2 },
      context({ m: saved }, { draft: new Map([['m', once]]) })
    )
    expect(again.changes.get('m')?.ModelPrice).toBe(1.2)
    expect(again.notices).toEqual({ draftIgnored: ['m'] })
  })

  it('points out audio prices the factor does not reach', () => {
    const saved = { ModelRatio: 0.15 }
    const result = plan(
      'm',
      { kind: 'multiply', factor: 2 },
      context(
        { m: saved },
        {
          entries: new Map([
            entry('m', {
              configured: saved,
              billing_details: { audio_input_price: 1 },
            }),
          ]),
        }
      )
    )
    expect(result.notices).toEqual({ audioKept: ['m'] })
  })

  it('points out output prices the engine fixes by model name', () => {
    const saved = { ModelRatio: 1.5, CompletionRatio: 2 }
    const result = plan(
      'm',
      { kind: 'multiply', factor: 2 },
      context(
        { m: saved },
        {
          entries: new Map([
            entry('m', {
              configured: saved,
              effective: { ...saved, CompletionRatio: 5 },
            }),
          ]),
        }
      )
    )
    expect(result.notices).toEqual({ outputForced: ['m'] })
  })

  it.each([
    ['no saved price', {}, 'There is no saved price to multiply.'],
    [
      'an expression without separate prices',
      expressionPrice('max(p * 2, 100)'),
      'This price uses a formula that a factor cannot change. Edit it in the editor.',
    ],
    [
      'a task expression',
      expressionPrice('tier("base", u("seconds") * 0.4)'),
      'This price uses a formula that a factor cannot change. Edit it in the editor.',
    ],
    [
      'provider prices',
      {
        ModelPrice: 1,
        'billing_setting.plugin_billing_expr': { kling: 'u("seconds") * 1' },
      },
      'Its providers have their own prices. Change them in the editor.',
    ],
    [
      'a price that leaves the supported range',
      { ModelPrice: Number.MAX_VALUE },
      'The adjusted price is outside the supported range.',
    ],
  ])('skips a model with %s and says why', (_case, saved, reason) => {
    const result = multiply(saved as PricingValues, 2)
    expect(result.changes.size).toBe(0)
    expect(result.skipped).toEqual([{ name: 'm', reason }])
  })
})

describe('copying a model', () => {
  it('copies an expression or a per-call price without its old ratios', () => {
    const expression = expressionPrice(TIERED)
    expect(copiedModelPrice({ ...expression, ModelRatio: 1 })).toEqual(
      expression
    )
    expect(copiedModelPrice({ ModelPrice: 0.04, ModelRatio: 1 })).toEqual({
      'billing_setting.billing_mode': 'ratio',
      ModelPrice: 0.04,
    })
  })

  it('asks for a conversion of old token ratios', () => {
    expect(copiedModelPrice({ ModelRatio: 1.5 })).toBeNull()
  })
})

describe('what an administrator is told first', () => {
  it.each<[string, Partial<BatchPricingContext>, PricingValues]>([
    ['the page knows it as a task model', { taskModels: new Set(['m']) }, {}],
    [
      'it has a usage schema',
      {
        entries: new Map([
          entry('m', {
            usage_schema: { seconds: { type: 'number', unit: 'second' } },
          }),
        ]),
      },
      { ModelPrice: 1 },
    ],
    [
      'a provider offers it',
      {
        entries: new Map([
          entry('m', {
            plugin_variants: [
              {
                plugin_key: 'kling',
                plugin_name: 'Kling',
                usage_schema: {},
                configured: '',
                effective: '',
                compatible: false,
              },
            ],
          }),
        ]),
      },
      {},
    ],
    [
      'its price reads task usage',
      {},
      expressionPrice('tier("base", u("seconds") * 0.4)'),
    ],
  ])(
    'never sets, copies or pastes a price for a task model: %s',
    (_case, fields, saved) => {
      const edits: BatchPriceEdit[] = [
        TOKEN_EDIT,
        { kind: 'request', price: 1 },
        { kind: 'copy', price: expressionPrice(TIERED) },
      ]
      for (const edit of edits) {
        const result = plan('m', edit, context({ m: saved }, fields))
        expect(result.changes.size).toBe(0)
        expect(result.skipped).toEqual([
          {
            name: 'm',
            reason:
              'Task models are priced by usage. Set their price in the editor.',
          },
        ])
      }
    }
  )

  it.each<[string, PricingValues, BatchPriceEdit, string[]]>([
    ['tiers are lost', expressionPrice(TIERED), TOKEN_EDIT, ['rulesLost']],
    [
      'a request rule is lost',
      expressionPrice(
        '(tier("base", p * 3 + c * 15)) * (param("service_tier") == "fast" ? 2 : 1)'
      ),
      TOKEN_EDIT,
      ['rulesLost'],
    ],
    [
      'billing changes to per call',
      { ModelRatio: 1 },
      { kind: 'request', price: 1 },
      ['toRequest'],
    ],
    [
      'billing changes to per token',
      { ModelPrice: 1 },
      TOKEN_EDIT,
      ['toToken'],
    ],
    [
      'a per-call expression becomes per token',
      expressionPrice('tier("image", fixed(0.01)) * image_count'),
      TOKEN_EDIT,
      ['toToken'],
    ],
    [
      'image, audio and cache prices are lost',
      expressionPrice(
        'tier("base", p * 5 + cr * 1.25 + img * 8 + ai * 10 + c * 30)'
      ),
      TOKEN_EDIT,
      ['mediaPricesLost', 'cachePricesLost'],
    ],
    [
      'the cache ratio is lost',
      { ModelRatio: 1, CacheRatio: 0.1 },
      TOKEN_EDIT,
      ['cachePricesLost'],
    ],
    [
      'the cache price stays',
      { ModelRatio: 1, CacheRatio: 0.1 },
      { ...TOKEN_EDIT, cacheRead: 0 },
      [],
    ],
    [
      'a plain price changes to another',
      expressionPrice('tier("base", p * 1 + c * 2)'),
      TOKEN_EDIT,
      [],
    ],
  ])('marks the model when %s', (_case, saved, edit, notices) => {
    const result = plan('m', edit, context({ m: saved }))
    expect(Object.keys(result.notices)).toEqual(notices)
  })

  it('marks a model that follows a built-in price, for every kind of change', () => {
    const saved = expressionPrice('tier("base", p * 1 + c * 2)')
    const prices = context({ m: saved }, { entries: new Map([entry('m')]) })
    for (const edit of [
      TOKEN_EDIT,
      { kind: 'multiply', factor: 2 },
    ] satisfies BatchPriceEdit[]) {
      expect(plan('m', edit, prices).notices.builtinFixed).toEqual(['m'])
    }
  })

  it('marks NovelAI models only while the price table is on', () => {
    const name = 'nai-diffusion-4'
    const saved = { [name]: { ModelPrice: 1 } }
    const edit: BatchPriceEdit = { kind: 'request', price: 2 }
    expect(
      plan(name, edit, context(saved, { novelAIPricing: true })).notices
    ).toEqual({ novelAI: [name] })
    expect(plan(name, edit, context(saved)).notices).toEqual({})
  })

  it('marks an unsaved change that is about to be replaced', () => {
    const result = plan(
      'm',
      TOKEN_EDIT,
      context({ m: { ModelPrice: 1 } }, { draft: new Map() })
    )
    expect(result.notices.draftReplaced).toEqual(['m'])
  })
})
