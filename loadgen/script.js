import http from 'k6/http';
import { check, sleep } from 'k6';

export const options = {
  stages: [
    { duration: '1m', target: 10 },
    { duration: '2m', target: 25 },
    { duration: '5m', target: 50 },
    { duration: '2m', target: 0 },
  ],
  thresholds: {
    http_req_failed: ['rate<0.05'],
    http_req_duration: ['p(95)<1500'],
  },
};

const base = __ENV.TARGET_URL || 'http://10.10.1.12:8080';
http.setResponseCallback(http.expectedStatuses(200, 201, 409));
const skus = ['sku-1001', 'sku-1002', 'sku-1003', 'sku-1004'];

export default function () {
  const sku = skus[Math.floor(Math.random() * skus.length)];
  if (Math.random() < 0.45) {
    const res = http.get(`${base}/api/inventory/${sku}`, { tags: { endpoint: 'inventory-read' } });
    check(res, { 'inventory returns 200': (r) => r.status === 200 });
  } else {
    const res = http.post(`${base}/api/orders`, JSON.stringify({ sku, quantity: 1 }), {
      headers: { 'Content-Type': 'application/json' },
      tags: { endpoint: 'create-order' },
    });
    check(res, { 'order accepted or stock exhausted': (r) => r.status === 201 || r.status === 409 });
  }
  sleep(0.1 + Math.random() * 0.2);
}
