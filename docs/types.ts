/**
 * Types of the Toko API for the shopping path: sign-in, catalog, cart, checkout and
 * orders.
 *
 * `openapi.yaml` is the source. The names here are its schema names, and where the two
 * differ the spec is right. For reviews, Q&A, loyalty, notifications, alerts, push and
 * the admin endpoints, generate the types from the spec:
 *
 *   npx openapi-typescript openapi.yaml -o api.gen.ts
 *
 * Money is an integer number of rupiah. Times are RFC 3339 strings.
 */

// Answers

/** Most answers. Some endpoints answer without `data`; the spec says which. */
export interface ApiResponse<T> {
  data: T;
}

export interface Pagination {
  page: number;
  perPage: number;
  totalItems: number;
}

export interface PaginatedResponse<T> {
  data: T[];
  pagination: Pagination;
}

export interface ApiError {
  error: {
    /** Decide by this, not by `message`. */
    code: string;
    message: string;
    details?: unknown;
  };
}

// Sign-in and account

export type Locale = 'id' | 'en';

export interface User {
  id: string;
  name: string;
  email: string;
  phone?: string;
  /** Global roles. Only `admin` still has a meaning: the platform admin pages. */
  roles: string[];
  /** Role in the store of the request. Only from GET /auth/me. */
  role?: 'owner' | 'admin' | 'manager' | 'catalog' | 'fulfillment' | 'support' | 'analyst' | 'customer';
  /** What the role allows. Only from GET /auth/me. */
  permissions?: string[];
  emailVerified: boolean;
  /** Language of the mail to this person. */
  locale: Locale;
  createdAt: string;
  updatedAt: string;
}

/** Answered with `ApiResponse<User>` and no token: sign in next. */
export interface RegisterRequest {
  name: string;
  email: string;
  /** 8 to 200 characters. */
  password: string;
  locale?: Locale;
  /** The `ref` of a shared link. A code that does not work is ignored. */
  referralCode?: string;
}

export interface LoginRequest {
  email: string;
  password: string;
}

export interface LoginResponse {
  user: User;
  accessToken: string;
  accessTokenExpiresAt: string;
  refreshTokenExpiresAt: string;
}

/** 401 of POST /auth/login for an account with two-factor sign-in. */
export interface TwoFactorRequiredError {
  error: {
    code: 'TWO_FACTOR_REQUIRED';
    message: string;
    /** Send `challengeToken` with a code to POST /auth/2fa/verify. */
    details: { challengeToken: string; expiresAt: string; methods: ('totp' | 'recovery_code')[] };
  };
}

export interface AddressRequest {
  label?: string;
  receiverName: string;
  phone: string;
  country?: string;
  province?: string;
  /** The checkout needs it. */
  city?: string;
  postalCode?: string;
  addressLine1: string;
  addressLine2?: string;
  isDefault?: boolean;
}

export interface Address extends AddressRequest {
  id: string;
  isDefault: boolean;
  createdAt?: string;
  updatedAt?: string;
}

// Store

/** GET /storefront/config. Hide a feature whose switch is false or missing. */
export interface StorefrontConfig {
  tenant: { id: string; slug: string; name: string };
  branding: { logoUrl: string | null; faviconUrl: string | null; primaryColor: string | null; tagline: string | null };
  contact: { email: string | null; phone: string | null; whatsapp: string | null; address: string | null };
  social: { instagram: string | null; facebook: string | null; tiktok: string | null };
  locale: { default: Locale; currency: string };
  features: {
    orderEvents: boolean;
    supportChat: boolean;
    recommendationsV2: boolean;
    experiments: boolean;
    cartReminders: boolean;
    loyaltyProgram: boolean;
    referrals: boolean;
    bundles: boolean;
    quantityPricing: boolean;
    newsletterDoubleOptIn: boolean;
    mediaUploads: boolean;
    staffTwoFactor: boolean;
  };
}

// Catalog

export interface CategoryRef {
  id: string;
  name: string;
  slug: string;
}

export interface Category extends CategoryRef {
  parentId?: string;
}

export type Brand = CategoryRef;

/** Query of GET /products. */
export interface ProductListParams {
  /** At most 200 characters. */
  q?: string;
  /** Slugs, separated by commas, at most 20. */
  category?: string;
  brand?: string;
  minPrice?: number;
  maxPrice?: number;
  /** 1 to 5. */
  minRating?: number;
  onSale?: boolean;
  inStock?: boolean;
  sort?: 'price:asc' | 'price:desc' | 'title:asc' | 'title:desc' | 'popularity:desc' | 'rating:desc';
  include?: 'facets';
  page?: number;
  /** Default 20, at most 100. */
  limit?: number;
}

export interface ProductListItem {
  id: string;
  title: string;
  slug: string;
  price: number;
  /** The former price, when the product is on sale. */
  compareAt?: number;
  inStock: boolean;
  stock: number;
  thumbnail?: string;
  badges: string[];
  categoryId?: string;
  categoryName?: string;
  brandId?: string;
  brandName?: string;
  rating: number;
  reviewCount: number;
}

export interface Suggestion {
  title: string;
  slug: string;
}

export interface ProductSearchMeta {
  /** `fuzzy`: no exact match, `data` has similar titles. */
  searchMode: 'fts' | 'fuzzy';
  correctedQuery?: string;
  /** At most 5, only when nothing was found. */
  suggestions?: Suggestion[];
}

export interface FacetTerm {
  id: string;
  name: string;
  slug: string;
  count: number;
}

/** min <= price < max. `max` is null in the last bucket. */
export interface PriceBucket {
  min: number;
  max: number | null;
  count: number;
}

export interface ProductFacets {
  categories: FacetTerm[];
  brands: FacetTerm[];
  price: { buckets: PriceBucket[] };
  inStock: { true: number; false: number };
}

/** GET /products. `meta` comes with `q`, `facets` with `include=facets`. */
export interface ProductListResponse extends PaginatedResponse<ProductListItem> {
  meta?: ProductSearchMeta;
  facets?: ProductFacets;
}

export interface ProductVariant {
  id: string;
  sku?: string;
  price: number;
  stock: number;
  attributes: Record<string, unknown>;
}

export interface ImageVariant {
  url: string;
  width: number;
  height: number;
}

/** `width`, `height` and `variants` are filled for images uploaded through the API. */
export interface ProductImage {
  id: string;
  url: string;
  altText: string;
  position: number;
  width?: number;
  height?: number;
  variants: { thumb?: ImageVariant; medium?: ImageVariant; large?: ImageVariant };
}

export interface PriceTier {
  minQty: number;
  unitPrice: number;
}

export interface BundleOffer {
  id: string;
  name: string;
  price: number;
  savings: number;
  items: {
    productId: string;
    variantId: string;
    title: string;
    slug: string;
    qty: number;
    unitPrice: number;
    thumbnail: string | null;
  }[];
}

export interface ProductDetail {
  id: string;
  title: string;
  slug: string;
  description: string;
  price: number;
  compareAt?: number;
  inStock: boolean;
  stock: number;
  thumbnail?: string;
  badges: string[];
  variants: ProductVariant[];
  images: string[];
  /** The same images with sizes and alternative text. */
  imageDetails: ProductImage[];
  specs: { key: string; value: string }[];
  brand?: CategoryRef;
  categoryPath?: string[];
  /** Empty while the feature is off. */
  priceTiers: PriceTier[];
  /** Empty while the feature is off. */
  bundles: BundleOffer[];
}

// Cart

export interface CreateCartResponse {
  cartId: string;
  anonId?: string | null;
  voucher?: string | null;
}

export interface AddCartItemRequest {
  productId: string;
  variantId?: string | null;
  /** The flash sale the product is bought in. */
  campaignId?: string | null;
  qty: number;
}

export interface CartItem {
  id: string;
  productId: string;
  variantId?: string | null;
  campaignId?: string | null;
  title: string;
  slug: string;
  qty: number;
  unitPrice: number;
  /** The price without a flash sale or a quantity price. */
  baseUnitPrice: number;
  subtotal: number;
  imageUrl?: string | null;
}

export interface CartPricing {
  subtotal: number;
  discount: number;
  /** The part of `discount` that comes from bundles. */
  bundleDiscount: number;
  tax: number;
  /** Always 0 here. The checkout adds it. */
  shipping: number;
  total: number;
}

export interface CartBundle {
  bundleId: string;
  name: string;
  qty: number;
  discount: number;
}

export interface CartPriceChange {
  itemId: string;
  productId: string;
  variantId: string | null;
  title: string;
  from: number;
  to: number;
}

export interface Cart {
  id: string;
  anonId?: string | null;
  /** Code of the applied voucher. */
  voucher?: string | null;
  items: CartItem[];
  pricing: CartPricing;
  currency: string;
  bundles: CartBundle[];
  /** Lines whose price changed since the cart was last read. */
  priceChanges: CartPriceChange[];
}

/** POST /carts/{id}/quote/shipping, answered with `ApiResponse<ShippingRate[]>`. */
export interface ShippingQuoteRequest {
  /** City. */
  destination: string;
  courier: string;
}

export interface ShippingRate {
  courier: string;
  /** Checkout takes `<courier>-<service>`, for example `jne-reg`. */
  service: string;
  cost: number;
  /** Days, for example `2-3`. */
  etd: string;
}

// Checkout and payment

export type PaymentMethod =
  | 'bank_transfer'
  | 'virtual_account'
  | 'credit_card'
  | 'ewallet_gopay'
  | 'ewallet_ovo'
  | 'ewallet_dana';

export interface CheckoutRequest {
  cartId: string;
  shippingAddressId: string;
  /** `<courier>-<service>`, for example `jne-reg`. */
  shippingService: string;
  /** The cost the shopper saw. Another cost now is 409 SHIPPING_COST_CHANGED. */
  shippingCost?: number;
  paymentMethod: PaymentMethod;
  /** At most 500 characters. */
  notes?: string;
  /** The total the shopper saw. A higher one is 409 PRICE_CHANGED. */
  expectedTotal?: number;
}

export interface CheckoutResponse {
  orderId: string;
  orderNumber: string;
  status: string;
  total: number;
  currency: string;
  paymentMethod: string;
  /** Empty when no payment link could be made. Ask again with POST /payments/intent. */
  paymentUrl: string;
  paymentExpiry: string | null;
  createdAt: string;
}

export interface PaymentStatus {
  status: 'PENDING' | 'PAID' | 'FAILED' | 'EXPIRED' | 'PARTIALLY_REFUNDED' | 'REFUNDED' | 'REFUND_PENDING';
}

// Orders

export interface OrderListItem {
  id: string;
  orderNumber: string;
  status:
    | 'pending_payment'
    | 'paid'
    | 'packed'
    | 'shipped'
    | 'out_for_delivery'
    | 'delivered'
    | 'cancelled'
    | 'expired';
  /** In Indonesian. */
  statusLabel: string;
  total: number;
  currency: string;
  itemCount: number;
  thumbnailUrl: string;
  paymentMethod: string;
  createdAt: string;
  updatedAt: string;
}

export interface OrderDetail extends OrderListItem {
  user: { id: string; name: string; email: string };
  items: {
    id: string;
    productId: string;
    variantId?: string | null;
    productTitle: string;
    productSlug: string;
    qty: number;
    unitPrice: number;
    subtotal: number;
    imageUrl: string;
  }[];
  shippingAddress: {
    receiverName: string;
    phone: string;
    addressLine1: string;
    addressLine2?: string | null;
    city: string;
    province: string;
    postalCode: string;
    country: string;
  };
  pricing: { subtotal: number; discount: number; tax: number; shipping: number; total: number };
  voucher?: { code: string; discount: number } | null;
  shipping?: { courier: string; service: string; trackingNumber?: string | null; shippedAt?: string | null } | null;
  payment: {
    method: string;
    methodLabel: string;
    status: 'pending' | 'paid' | 'failed';
    paymentUrl?: string;
    expiryAt?: string | null;
  };
  notes?: string | null;
  statusHistory: { status: string; timestamp: string }[];
}

export type OrderShipmentStatus = 'pending' | 'picked_up' | 'in_transit' | 'on_delivery' | 'delivered' | 'failed';

/** GET /orders/{orderId}/shipment */
export interface OrderShipment {
  orderId: string;
  trackingNumber: string;
  courier: string;
  service: string;
  status: OrderShipmentStatus;
  statusLabel: string;
  estimatedDelivery?: string;
  shippedAt: string;
  tracking: { timestamp: string; status: OrderShipmentStatus; location: string; description: string }[];
}

/** Data of `order.snapshot` and `order.updated` in GET /orders/{orderId}/events. */
export interface OrderEvent {
  orderId: string;
  /** In capitals, for example `PENDING_PAYMENT`. */
  status: string;
  paymentStatus: string | null;
  updatedAt: string;
}
