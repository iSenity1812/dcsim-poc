# Đặc tả Mô hình Toán học & Vật lý Phần cứng (DC Hardware Simulation Model)

Tài liệu này mô tả các phương trình toán học chuẩn công nghiệp được sử dụng trong `sim-daemon` nhằm sinh dữ liệu telemetry có tương quan vật lý (**Correlated Telemetry**) giữa tải tính toán (CPU), nhiệt độ, tốc độ quạt và công suất tiêu thụ cho một máy chủ Data Center (server 2U).

---

## 1. Mô hình Công suất Máy chủ (Server Power Model)

Tổng công suất tiêu thụ tức thời của một máy chủ ($P_{sys}$) được phân rã thành 3 thành phần độc lập: công suất nền hệ thống, công suất CPU (có tính đến dòng rò nhiệt), và công suất cụm quạt tản nhiệt:

$$P_{sys}(t) = P_{base} + P_{cpu}(u, T) + P_{fan}(N)$$

### 1.1. Công suất động phi tuyến của CPU (Sub-linear Power Model)

Dựa trên nghiên cứu kinh điển của Google về hạ tầng Data Center (*Fan et al., ISCA 2007*), công suất tiêu thụ của CPU không hoàn toàn tuyến tính theo % tải ($u \in [0, 1]$) do các cơ chế quản lý điện năng hiện đại (DVFS, C-states, Turbo Boost):

$$P_{cpu,base}(u) = P_{cpu,idle} + (P_{cpu,max} - P_{cpu,idle}) \cdot u^{\alpha}$$

* $u \in [0, 1]$: Tỷ lệ sử dụng CPU thực tế (tổng hợp từ Base Host và các Workload container).
* $\alpha \in [0.75, 1.0]$: Hệ số phi tuyến (mặc định $\alpha = 0.85$ cho các dòng server x86 hiện đại).

### 1.2. Công suất dòng rò nhiệt (Thermal Leakage Power)

Trong vi mạch bán dẫn CMOS, dòng rò tĩnh (subthreshold leakage current) tăng theo nhiệt độ bán dẫn $T(t)$. Khi chip nóng vượt ngưỡng tham chiếu $T_{ref}$ (thường là $40^\circ\text{C}$), công suất tiêu thụ thực tế của CPU tăng thêm khoảng $1\%\text{–}2\%$ cho mỗi $^\circ\text{C}$:

$$P_{cpu}(u, T) = P_{cpu,base}(u) \cdot \Big(1 + \beta \cdot \max(0,\; T(t) - T_{ref})\Big)$$

* $\beta = 0.015\text{ }^\circ\text{C}^{-1}$: Hệ số tăng công suất theo nhiệt độ ($1.5\% / ^\circ\text{C}$).

---

## 2. Mô hình Nhiệt động học (Lumped-Capacitance RC Thermal Model)

Dựa trên phép tương tự Điện – Nhiệt (*Electrical–Thermal Analogy*, chuẩn hóa trong mô hình **HotSpot** và các tài liệu tản nhiệt của **ASHRAE**), cụm CPU + khối tản nhiệt (heatsink) được mô hình hóa như một mạch RC bậc 1:

$$C_{th} \frac{dT(t)}{dt} = P_{cpu}(t) - \frac{T(t) - T_{amb}}{R_{th}(N)}$$

Trong đó:

* $T(t)$: Nhiệt độ gói CPU ($^\circ\text{C}$).
* $T_{amb}$: Nhiệt độ khí lạnh đầu vào tủ Rack / hành lang lạnh ($^\circ\text{C}$, theo chuẩn ASHRAE TC 9.9 thường nằm trong khoảng $18^\circ\text{C}\text{–}27^\circ\text{C}$).
* $C_{th}$: Nhiệt dung tương đương của khối tản nhiệt ($\text{J}/^\circ\text{C}$), quyết định **quán tính nhiệt** ($\tau = R_{th} \cdot C_{th}$).
* $R_{th}(N)$: Nhiệt trở tương đương từ CPU ra không khí ($^\circ\text{C}/\text{W}$), phụ thuộc trực tiếp vào tốc độ quạt $N(t)$.

### 2.1. Nhiệt trở động phụ thuộc lưu lượng gió

Khả năng tản nhiệt đối lưu cưỡng bức phụ thuộc vào lưu lượng gió đi qua lá tản nhiệt (tỷ lệ thuận với tốc độ quạt $N$). Khi quạt quay nhanh, $R_{th}$ giảm xuống tiệm cận $R_{min}$; khi quạt ngừng quay ($N = 0$), hệ thống chỉ còn đối lưu tự nhiên với nhiệt trở rất cao $R_{passive}$:

$$R_{th}(N) = R_{min} + \frac{R_{passive} - R_{min}}{1 + \left(\frac{N(t)}{N_{ref}}\right)^{\gamma}}$$

* $R_{min}$: Nhiệt trở tối thiểu khi lưu lượng gió cực đại ($^\circ\text{C}/\text{W}$).
* $R_{passive}$: Nhiệt trở đối lưu thụ động khi kẹt quạt ($^\circ\text{C}/\text{W}$).
* $\gamma \approx 0.8$: Hệ số truyền nhiệt đối lưu thực nghiệm (từ quan hệ số Nusselt–Reynolds cho dòng khí chảy rối qua lá tản nhiệt).

### 2.2. Rời rạc hóa cho Simulation Tick Loop

Với bước thời gian rời rạc $\Delta t = 1\text{s}$ (Forward Euler), nhiệt độ tại bước $t + \Delta t$ được cập nhật theo:

$$T_{t+1} = T_t + \frac{\Delta t}{C_{th}} \left( P_{cpu,t} - \frac{T_t - T_{amb}}{R_{th}(N_t)} \right) + \epsilon_T$$

*(với $\epsilon_T \sim \mathcal{U}(-0.075, +0.075)^\circ\text{C}$ là nhiễu cảm biến nhiệt).*

---

## 3. Mô hình Quạt & Điều khiển BMC (Fan Affinity Laws & Control)

### 3.1. Định luật đồng dạng quạt (Fan Affinity Laws)

Theo chuẩn cơ học chất lỏng và HVAC (ASHRAE), với cùng một hệ thống đường khí (chassis), công suất tiêu thụ của quạt tỷ lệ thuận với **lập phương (bậc 3)** của tốc độ quay $N$:

$$P_{fan}(N) = P_{fan,max} \cdot \left(\frac{N(t)}{N_{max}}\right)^3$$

### 3.2. Đường cong điều khiển BMC & Quán tính cơ học (Slew-Rate Limiting)

Bộ điều khiển BMC (như iDRAC, iLO) điều chỉnh tốc độ quạt mục tiêu $N_{target}$ dựa trên nhiệt độ CPU theo đường cong tuyến tính từng đoạn (Piecewise Linear Fan Curve):

$$N_{target}(T) = \text{clamp}\Big(N_{min} + k_{fan} \cdot \max(0,\; T - T_{knee}),\; N_{min},\; N_{max}\Big)$$

Để mô phỏng quán tính cơ học của cánh quạt và tránh hiện tượng giật cục (oscillation), tốc độ quạt thực tế bị giới hạn tốc độ biến thiên (Slew-Rate Limit) mỗi giây:

$$N_{t+1} = N_t + \text{clamp}\Big(N_{target} - N_t,\; -\Delta N_{down},\; +\Delta N_{up}\Big)$$

* $\Delta N_{up} > \Delta N_{down}$: Quạt tăng tốc nhanh khi nóng để bảo vệ phần cứng, nhưng giảm tốc chậm hơn khi nguội để xả nốt nhiệt dư trong chassis.

---

## 4. Mô hình Lan truyền Sự cố (Fault Propagation Physics)

Thay vì gán cứng giá trị lỗi độc lập, các sự cố phần cứng tác động trực tiếp vào biến trạng thái vật lý của phương trình:

* **Kẹt quạt (`fan_fail`):**
1. Đặt $N_{target} = 0$ và $\Delta N_{down} = 800\text{ RPM/s}$ (quạt mất điện, quay trớn rồi dừng hẳn sau ~3 giây).
2. Khi $N \to 0$, công thức (2.1) đẩy $R_{th}(N) \to R_{passive} = 1.35^\circ\text{C/W}$.
3. Nhiệt độ $T(t)$ tăng vọt theo phương trình RC dù CPU đang ở trạng thái idle, kéo theo $P_{leak}(T)$ tăng theo (hiệu ứng **Thermal Runaway**), kích hoạt chuỗi cảnh báo cho bài toán Root Cause Analysis (RCA).


* **Mất nguồn dự phòng (`psu_fail`):**
* Chuyển trạng thái `ipmi_psu_healthy` từ `1` sang `0` (mất tính sẵn sàng N+1), trong khi server vẫn tiếp tục chạy trên nguồn còn lại để kiểm thử cảnh báo mức Warning/Degraded.



---

## 5. Bảng Tham số Hiệu chỉnh (Server 2U Tham chiếu)

| Tham số | Ký hiệu | Giá trị mặc định | Đơn vị | Ý nghĩa vật lý |
| --- | --- | --- | --- | --- |
| Công suất nền hệ thống | $P_{base}$ | `65.0` | $\text{W}$ | Mainboard, RAM, NIC, NVMe |
| Công suất CPU Idle | $P_{cpu,idle}$ | `25.0` | $\text{W}$ | CPU ở trạng thái rảnh |
| Công suất CPU Động Max | $P_{cpu,max} - P_{cpu,idle}$ | `155.0` | $\text{W}$ | TDP động khi tải 100% |
| Hệ số phi tuyến CPU | $\alpha$ | `0.85` | — | Đặc tính DVFS / Turbo |
| Nhiệt dung khối tản nhiệt | $C_{th}$ | `95.0` | $\text{J}/^\circ\text{C}$ | Hằng số thời gian $\tau \approx 28\text{–}35\text{s}$ |
| Nhiệt trở gió cực đại | $R_{min}$ | `0.16` | $^\circ\text{C}/\text{W}$ | Tản nhiệt tối ưu ở 100% RPM |
| Nhiệt trở đối lưu thụ động | $R_{passive}$ | `1.35` | $^\circ\text{C}/\text{W}$ | Khi quạt dừng hoàn toàn |
| Tốc độ quạt Min / Max | $N_{min} / N_{max}$ | `2000 / 7500` | $\text{RPM}$ | Dải hoạt động quạt server 2U |
| Công suất cụm quạt Max | $P_{fan,max}$ | `45.0` | $\text{W}$ | Tổng công suất quạt ở 100% RPM |
| Giới hạn tăng / giảm tốc quạt | $\Delta N_{up} / \Delta N_{down}$ | `350 / 250` | $\text{RPM/s}$ | Quán tính cơ học & hysteresis |

---

## 6. Tài liệu Tham khảo Chuẩn Công nghiệp

1. **Fan, X., Weber, W. D., & Barroso, L. A. (2007).** *Power Provisioning for a Warehouse-sized Computer.* Proceedings of the 34th Annual International Symposium on Computer Architecture (ISCA '07) — Cơ sở của mô hình công suất CPU phi tuyến $u^\alpha$.
2. **Skadron, K., et al. (2003).** *Temperature-Aware Microarchitecture (HotSpot Thermal Model).* University of Virginia — Cơ sở của mô hình mạch tương đương RC cho nhiệt động học vi xử lý.
3. **ASHRAE Technical Committee 9.9.** *Thermal Guidelines for Data Processing Environments* — Chuẩn nhiệt độ đầu vào ($T_{amb}$) và quản lý nhiệt độ Data Center.
4. **ASHRAE Handbook — HVAC Systems and Equipment.** *Fan Affinity Laws* — Chuẩn tính toán công suất quạt bậc 3 theo tốc độ quay.