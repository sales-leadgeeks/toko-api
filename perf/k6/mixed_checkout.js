// Shoppers buy the same few products at the same time: add to cart, draft, checkout.
// Every virtual user has an account of its own. Never run it against a store that is
// used for anything else: it creates accounts and orders.
//
//   k6 run -e BASE_URL=http://localhost:8080 -e VUS=20 -e HOT=3 perf/k6/mixed_checkout.js
//
// The API needs SHIPPING_PROVIDER=mock and rate limits above the load.
import http from 'k6/http';
import { check, sleep } from 'k6';
import exec from 'k6/execution';

const base = `${__ENV.BASE_URL || 'http://localhost:8080'}/api/v1`;
const vus = Number(__ENV.VUS || 20);
const hot = Number(__ENV.HOT || 3); // how many products everybody buys

// Sold out is a normal answer.
http.setResponseCallback(http.expectedStatuses(200, 201, 400));
export const options = {
  vus,
  duration: __ENV.DURATION || '1m',
  setupTimeout: '3m',
  thresholds: {
    'http_req_duration{name:add}': [`p(95)<${__ENV.HTTP_P95 || 250}`],
    'http_req_duration{name:draft}': [`p(95)<${__ENV.HTTP_P95 || 250}`],
    'http_req_duration{name:checkout}': [`p(95)<${__ENV.CHECKOUT_P95 || 500}`],
    http_req_failed: ['rate<0.01'],
  },
  summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max', 'count'],
};

const json = { 'Content-Type': 'application/json' };
const guest = { ...json, 'X-CSRF-Token': 'k6', Cookie: 'X-CSRF-Token=k6' };
const post = (path, body, headers, name) => http.post(base + path, JSON.stringify(body), { headers, tags: { name } });

export function setup() {
  const run = Date.now();
  const shoppers = [];
  for (let i = 0; i < vus; i++) {
    const login = { email: `k6-${run}-${i}@example.test`, password: 'Password123!' };
    post('/auth/register', { name: `K6 ${i}`, ...login }, guest, 'setup');
    const token = post('/auth/login', login, guest, 'setup').json('data.accessToken');
    if (!token) throw new Error('setup: sign-in failed');
    const headers = { ...json, Authorization: `Bearer ${token}` };
    const address = post('/users/me/addresses', {
      label: 'Rumah', receiverName: 'K6', phone: '08123456789', addressLine1: 'Jl. Uji 1', city: 'Jakarta',
      province: 'DKI Jakarta', postalCode: '10110', country: 'ID', isDefault: true,
    }, headers, 'setup');
    shoppers.push({ headers, address: address.json('data.id') || address.json('id') });
  }
  const list = http.get(`${base}/products?limit=${hot}&inStock=true`, { tags: { name: 'setup' } }).json('data');
  const products = list.map((p) => {
    const detail = http.get(`${base}/products/${p.slug}`, { tags: { name: 'setup' } }).json('data');
    return { id: detail.id, variant: detail.variants.sort((a, b) => b.stock - a.stock)[0].id };
  });
  return { run, shoppers, products };
}

export default function ({ run, shoppers, products }) {
  const { headers, address } = shoppers[exec.vu.idInTest - 1];
  const cart = http.get(`${base}/carts`, { headers, tags: { name: 'cart' } }).json('data.id');
  const p = products[Math.floor(Math.random() * products.length)];
  const added = post(`/carts/${cart}/items`, { productId: p.id, variantId: p.variant, qty: 1 }, headers, 'add');
  if (added.status !== 200) {
    check(added, { 'sold out when adding': (r) => r.status === 400 });
    sleep(1);
    return;
  }
  const order = { cartId: cart, shippingAddressId: address, shippingService: 'jne-REG', paymentMethod: 'bank_transfer' };
  check(post('/checkout/draft', order, headers, 'draft'), { 'draft answered': (r) => r.status === 201 });
  const key = `${run}-${exec.vu.idInTest}-${exec.scenario.iterationInTest}`;
  const placed = post('/checkout', order, { ...headers, 'Idempotency-Key': key }, 'checkout');
  check(placed, { 'ordered or sold out': (r) => r.status === 201 || r.json('error.code') === 'OUT_OF_STOCK' });
  sleep(Number(__ENV.THINK || 0.5));
}
