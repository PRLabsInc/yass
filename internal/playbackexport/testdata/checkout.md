# Playback of checkout

**4 steps**, **1 failed**, 3 file states, 2 files changed. Recorded with [yass](https://yass.prlabs.si/#playback) 0.1.13.

| Step | Result | Time | Command |
| ---: | --- | ---: | --- |
| 1 | ✓ ok | 310ms | `cat > cart.py <<'PY' def total(items): return sum(i['price'] * i['qty'] for i in items) PY` |
| 2 | ✓ ok | 420ms | `cat > test_cart.py <<'PY' from cart import total def test_discount(): assert total([{'pri…` |
| 3 | ✓ ok | 650ms | `python edit_cart.py --add-discount` |
| 4 | ✗ exit 1 | 2.1s | `pytest -q` |

## Step 1: ✓ ok

```sh
cat > cart.py <<'PY'
def total(items):
    return sum(i['price'] * i['qty'] for i in items)
PY
```

Files after this step: A `cart.py` +2 -0

```diff
diff --git a/cart.py b/cart.py
new file mode 100644
--- /dev/null
+++ b/cart.py
@@ -0,0 +1,2 @@
+def total(items):
+    return sum(i['price'] * i['qty'] for i in items)
```

## Step 2: ✓ ok

```sh
cat > test_cart.py <<'PY'
from cart import total

def test_discount():
    assert total([{'price': 10, 'qty': 2}], code='SAVE10') == 18
PY
```

Files after this step: A `test_cart.py` +5 -0

```diff
diff --git a/test_cart.py b/test_cart.py
new file mode 100644
--- /dev/null
+++ b/test_cart.py
@@ -0,0 +1,5 @@
+from cart import total
+
+def test_discount():
+    assert total([{'price': 10, 'qty': 2}], code='SAVE10') == 18
+
```

## Step 3: ✓ ok

```sh
python edit_cart.py --add-discount
```

stdout:

```
added discount() to cart.py
```

Files after this step: M `cart.py` +4 -1

```diff
diff --git a/cart.py b/cart.py
--- a/cart.py
+++ b/cart.py
@@ -1,2 +1,6 @@
-def total(items):
-    return sum(i['price'] * i['qty'] for i in items)
+def discount(code):
+    return 0.9 if code == 'SAVE10' else 1
+
+def total(items, code=None):
+    subtotal = sum(i['price'] * i['qty'] for i in items)
+    return subtotal * (1 - discount(code))
```

## Step 4: ✗ exit 1

```sh
pytest -q
```

stdout:

```
F                                                                        [100%]
=================================== FAILURES ===================================
    def test_discount():
>       assert total([{'price': 10, 'qty': 2}], code='SAVE10') == 18
E       assert 2.0 == 18

test_cart.py:4: AssertionError
1 failed in 0.04s
```

Not recorded: interactive shell sessions (yass ssh); browser and computer actions.
