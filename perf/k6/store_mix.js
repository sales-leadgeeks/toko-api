// A day in the store: visitors browse, customers look at their orders and carts, staff
// work in the admin. Use it with a database filled by perf/seed_large.sql.
//
// The default is about 50 requests per second. Raise VISITORS to find the limit.
//
//   k6 run -e BASE_URL=http://localhost:8080 -e CUSTOMER_TOKEN=... -e STAFF_TOKEN=... perf/k6/store_mix.js
//
// Without a token its part is left out. Every request is tagged with its route, so the
// summary shows which one is slow.
import http from 'k6/http';
import { check, sleep } from 'k6';

// 404 is a normal answer, for example a customer without a loyalty profile.
http.setResponseCallback(http.expectedStatuses(200, 404));

const base = `${__ENV.BASE_URL || 'http://localhost:8080'}/api/v1`;
const duration = __ENV.DURATION || '1m';
const visitors = Number(__ENV.VISITORS || 40);
const customers = Number(__ENV.CUSTOMERS || 10);
const staff = Number(__ENV.STAFF || 3);
const products = Number(__ENV.PRODUCTS || 20000);
const think = Number(__ENV.THINK || 1); // seconds between two requests of one person, on average

const any = (n) => 1 + Math.floor(Math.random() * n);
// Most visitors look at the same few products.
const product = () => (Math.random() < 0.8 ? any(200) : any(products));
const words = ['kaos', 'sepatu lari', 'jaket', 'kopi', 'meja kursi', 'kaso', 'laptop', 'tas'];
const word = () => encodeURIComponent(words[any(words.length) - 1]);

const visitor = {
  'GET /products': () => `/products?page=${any(5)}&limit=20&sort=${['newest', 'price:asc', 'popular'][any(3) - 1]}`,
  'GET /products?category': () => `/products?category=kategori-${any(180)}&minPrice=50000&maxPrice=500000&inStock=true`,
  'GET /products?q': () => `/products?q=${word()}`,
  'GET /products/{slug}': () => `/products/produk-${product()}`,
  'GET /products/{slug}/related': () => `/products/produk-${product()}/related`,
  'GET /categories': () => '/categories',
  'GET /brands': () => '/brands',
  'GET /search/suggestions': () => `/search/suggestions?q=${word().slice(0, 3)}`,
  'GET /recommendations/trending': () => '/recommendations/trending',
  'GET /flash-sales': () => '/flash-sales',
  'GET /storefront/config': () => '/storefront/config',
};
const customer = {
  'GET /orders': () => `/orders?page=${any(3)}&limit=10`,
  'GET /notifications': () => '/notifications?limit=20',
  'GET /notifications/unread-count': () => '/notifications/unread-count',
  'GET /carts': () => '/carts',
  'GET /favorites': () => '/favorites',
  'GET /loyalty/profile': () => '/loyalty/profile',
  'GET /auth/me': () => '/auth/me',
};
const admin = {
  'GET /admin/orders': () => `/admin/orders?page=${any(20)}&limit=20`,
  'GET /admin/orders?status': () => '/admin/orders?status=PAID&limit=20',
  'GET /admin/orders/stats': () => '/admin/orders/stats',
  'GET /admin/products': () => `/admin/products?page=${any(20)}&limit=20`,
  'GET /admin/inventory': () => `/admin/inventory?page=${any(20)}&limit=20`,
  'GET /admin/customers': () => `/admin/customers?page=${any(20)}&limit=20`,
  'GET /admin/analytics/overview': () => '/admin/analytics/overview',
  'GET /analytics/sales': () => '/analytics/sales',
  'GET /analytics/top-products': () => '/analytics/top-products',
  'GET /admin/payments/refund-needed': () => '/admin/payments/refund-needed',
};

const scenarios = { visitors: { executor: 'constant-vus', exec: 'visit', vus: visitors, duration } };
if (__ENV.CUSTOMER_TOKEN) scenarios.customers = { executor: 'constant-vus', exec: 'shop', vus: customers, duration };
if (__ENV.STAFF_TOKEN) scenarios.staff = { executor: 'constant-vus', exec: 'manage', vus: staff, duration };

// The SLO of docs/ops/SLO.md, for every route on its own.
const thresholds = { http_req_failed: ['rate<0.01'] };
const parts = [visitor, __ENV.CUSTOMER_TOKEN ? customer : {}, __ENV.STAFF_TOKEN ? admin : {}];
for (const name of parts.flatMap(Object.keys)) {
  thresholds[`http_req_duration{name:${name}}`] = [`p(95)<${__ENV.HTTP_P95 || 250}`];
}
export const options = { scenarios, thresholds, summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max', 'count'] };

function send(routes, token) {
  const names = Object.keys(routes);
  const name = names[any(names.length) - 1];
  const headers = token ? { Authorization: `Bearer ${token}` } : {};
  if (__ENV.TENANT_ID) headers['X-Tenant-ID'] = __ENV.TENANT_ID;
  const res = http.get(base + routes[name](), { headers, tags: { name } });
  check(res, { answered: (r) => r.status === 200 || r.status === 404 });
  sleep(think * 2 * Math.random());
}
export const visit = () => send(visitor, '');
export const shop = () => send(customer, __ENV.CUSTOMER_TOKEN);
export const manage = () => send(admin, __ENV.STAFF_TOKEN);
