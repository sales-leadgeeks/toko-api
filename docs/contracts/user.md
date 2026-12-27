# User Endpoints

> **Last Updated:** 2026-12-27

## 5.0 Update Profile

```http
PATCH /api/v1/users/me
Authorization: Bearer <token>
Content-Type: application/json
```

**Request:** only the fields to change. An absent field stays as it is; `"phone": ""` clears the number.
```json
{
  "name": "Budi Santoso",
  "phone": "08123456789",
  "locale": "en"
}
```

`locale` is the language of the mail to this person: `id` or `en`.

**Response:** `200 OK`
```json
{
  "data": {
    "id": "uuid-here",
    "name": "Budi Santoso",
    "email": "budi@example.com",
    "phone": "08123456789",
    "roles": ["customer"],
    "emailVerified": false,
    "locale": "en",
    "createdAt": "2025-12-07T10:00:00Z",
    "updatedAt": "2025-12-08T09:00:00Z"
  }
}
```

**Errors:** `400 VALIDATION_ERROR` when no fields are supplied, `name` is blank or
`locale` is unknown (`details.field: "locale"`); `401 UNAUTHORIZED` without a valid
token.

---

## 5.1 List Addresses

```http
GET /api/v1/users/me/addresses?page=1&limit=20
Authorization: Bearer <token>
```

Newest first. An optional field that is empty is left out.

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "address-uuid",
      "label": "Home",
      "receiverName": "John Doe",
      "phone": "+6281234567890",
      "country": "Indonesia",
      "province": "DKI Jakarta",
      "city": "Jakarta Selatan",
      "postalCode": "12190",
      "addressLine1": "Jl. Sudirman No. 123",
      "addressLine2": "Apt 45B",
      "isDefault": true,
      "createdAt": "2025-11-01T00:00:00Z",
      "updatedAt": "2025-11-01T00:00:00Z"
    }
  ],
  "pagination": {
    "page": 1,
    "perPage": 20,
    "totalItems": 3
  }
}
```

---

## 5.2 Create Address

```http
POST /api/v1/users/me/addresses
Content-Type: application/json
Authorization: Bearer <token>
```

**Request:**

```json
{
  "label": "Office",
  "receiverName": "John Doe",
  "phone": "+6281234567890",
  "country": "Indonesia",
  "province": "DKI Jakarta",
  "city": "Jakarta Pusat",
  "postalCode": "10110",
  "addressLine1": "Jl. Thamrin No. 1",
  "addressLine2": "Tower A, Floor 5",
  "isDefault": false
}
```

**Response:** `201 Created`

```json
{
  "data": {
    "id": "new-address-uuid",
    "label": "Office",
    "receiverName": "John Doe",
    "phone": "+6281234567890",
    "country": "Indonesia",
    "province": "DKI Jakarta",
    "city": "Jakarta Pusat",
    "postalCode": "10110",
    "addressLine1": "Jl. Thamrin No. 1",
    "addressLine2": "Tower A, Floor 5",
    "isDefault": false,
    "createdAt": "2025-12-07T10:00:00Z",
    "updatedAt": "2025-12-07T10:00:00Z"
  }
}
```

`receiverName`, `phone` and `addressLine1` are required (`400 VALIDATION_ERROR`). Send a `city` too: the
address can be saved without one, but [checkout](checkout.md) needs it to price the shipping. Texts are
trimmed; their format is not checked, and each has at most 500
characters. An account can have 100 addresses (`409 LIMIT_REACHED`). `isDefault: true` clears the flag on the other addresses.

---

## 5.3 Update Address

```http
PATCH /api/v1/users/me/addresses/{addressId}
Content-Type: application/json
Authorization: Bearer <token>
```

**Request:** every field is optional.

```json
{
  "label": "Home (Updated)",
  "isDefault": true
}
```

**Partial update semantics:**

- Only fields present in the body change. Absent fields keep their stored values, including `isDefault`
  (so `{"isDefault": true}` alone never touches the name, phone, city or address lines). `{}` is a no-op.
- `isDefault: true` clears the flag on the other addresses, `false` clears it on this one, `null` is
  `400 VALIDATION_ERROR`.
- Required fields (`receiverName`, `phone`, `city`, `postalCode`, `addressLine1`) cannot be emptied: an explicit
  `""`, blank or `null` returns `400 VALIDATION_ERROR` (e.g. `city is required`) and nothing is written.
- Optional fields (`label`, `country`, `province`, `addressLine2`) can be cleared with `""` or `null`.
- A value of the wrong type is `400 BAD_REQUEST`.

**Response:** `200 OK` with the whole address as in 5.2.

**Errors:** `404 NOT_FOUND`: no such address, or one of another customer.

---

## 5.4 Delete Address

```http
DELETE /api/v1/users/me/addresses/{addressId}
Authorization: Bearer <token>
```

**Response:** `204 No Content`

The default address can be deleted too. No other address becomes the default then.

**Errors:** `404 NOT_FOUND`: no such address, or one of another customer.
