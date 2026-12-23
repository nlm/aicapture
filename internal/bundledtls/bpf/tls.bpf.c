// SPDX-License-Identifier: MIT OR GPL-2.0-only
//
// Reads what programs pass to their own copy of a TLS library, and notes
// which TCP connection each piece belongs to.
//
// Kernel types are minimal CO-RE definitions; field offsets are relocated
// against the running kernel's BTF at load time.

typedef unsigned char __u8;
typedef unsigned short __u16;
typedef unsigned int __u32;
typedef unsigned long long __u64;
typedef int __s32;
typedef __u16 __be16;
typedef __u32 __be32;

#define SEC(name) __attribute__((section(name), used))
#define __always_inline inline __attribute__((always_inline))
#define NULL ((void *)0)
#define __uint(name, val) int (*name)[val]
#define __type(name, val) typeof(val) *name

#define AF_INET 2
#define AF_INET6 10

#define BPF_MAP_TYPE_LRU_HASH 9
#define BPF_MAP_TYPE_RINGBUF 27
#define BPF_ANY 0

#define EVENT_DATA 1   /* readable data */
#define EVENT_SENT 2   /* a thread wrote to a socket what it had encrypted */
#define EVENT_CLOSED 3 /* a socket was closed */

#define DIR_WRITE 0
#define DIR_READ 1

#define CHUNK 16384
#define MAX_CHUNKS 4096 /* 64 MiB in one call */
#define PAGE 4096
#define TLS_APPLICATION_DATA 23

#pragma clang attribute push(__attribute__((preserve_access_index)), apply_to = record)

struct in6_addr {
	__u8 in6_u[16];
};

struct sock_common {
	__be32 skc_daddr;
	__be32 skc_rcv_saddr;
	__be16 skc_dport;
	__u16 skc_num;
	__u16 skc_family;
	struct in6_addr skc_v6_daddr;
	struct in6_addr skc_v6_rcv_saddr;
};

struct sock {
	struct sock_common __sk_common;
};

#pragma clang attribute pop

/* Registers at a probe, as defined by the x86-64 kernel ABI. */
struct pt_regs {
	__u64 r15, r14, r13, r12, bp, bx, r11, r10, r9, r8, ax, cx, dx, si, di;
	__u64 orig_ax, ip, cs, flags, sp, ss;
};

/* The all-zero tuple means that the connection is not known. */
struct tuple {
	__u16 family;
	__u16 sport;
	__u16 dport;
	__u16 pad;
	__u8 saddr[16];
	__u8 daddr[16];
};

/* Followed by len bytes of data. size - len bytes could not be read. */
struct header {
	__u64 ktime_ns;
	__u64 session;
	__u64 offset; /* of this piece within the session's direction */
	__u32 pid;
	__u32 tid;
	__u32 size;
	__u32 len;
	struct tuple tuple;
	__u8 kind;
	__u8 dir;
	__u8 unsent; /* an EVENT_SENT will name the connection */
	__u8 pad[5];
};

/* Keeps the layout in the BTF so bpf2go can generate the Go type. */
struct header *header_type_hint;

/* What a thread is doing, to connect library calls with socket calls. */
struct thread {
	struct tuple sent;
	struct tuple received;
	__u64 reader; /* session that used the received data */
	__u32 unsent;
	__u32 pad;
};

struct call {
	__u64 session;
	__u64 buf;
	__u64 len;
	__u64 ad;
	__u64 ad_len;
};

struct stream_key {
	__u64 session;
	__u32 pid;
	__u32 dir;
};

static void *(*bpf_map_lookup_elem)(void *map, const void *key) = (void *)1;
static long (*bpf_map_update_elem)(void *map, const void *key, const void *value,
				   __u64 flags) = (void *)2;
static long (*bpf_map_delete_elem)(void *map, const void *key) = (void *)3;
static __u64 (*bpf_ktime_get_ns)(void) = (void *)5;
static __u64 (*bpf_get_current_pid_tgid)(void) = (void *)14;
static long (*bpf_probe_read_user)(void *dst, __u32 size, const void *src) = (void *)112;
static long (*bpf_probe_read_kernel)(void *dst, __u32 size, const void *src) = (void *)113;
static void *(*bpf_ringbuf_reserve)(void *ringbuf, __u64 size, __u64 flags) = (void *)131;
static void (*bpf_ringbuf_submit)(void *data, __u64 flags) = (void *)132;

static long (*bpf_copy_from_user)(void *dst, __u32 size, const void *src) = (void *)148;
static long (*bpf_loop)(__u32 n, void *callback, void *ctx, __u64 flags) = (void *)181;

char __license[] SEC("license") = "Dual MIT/GPL";

/* Whether probes may wait for memory to be loaded. Older kernels don't allow
 * that, see loadProbes. */
const volatile __u8 can_wait = 1;

/* read_user also reads memory that isn't loaded, for example because it was
 * swapped out. */
static __always_inline long read_user(void *dst, __u32 size, const void *src)
{
	long err = bpf_probe_read_user(dst, size, src);

	if (err && can_wait)
		err = bpf_copy_from_user(dst, size, src);
	return err;
}

/* Programs seen using a hooked library; socket calls of others are ignored. */
struct {
	__uint(type, BPF_MAP_TYPE_LRU_HASH);
	__type(key, __u32);
	__type(value, __u8);
	__uint(max_entries, 4096);
} programs SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_LRU_HASH);
	__type(key, __u64);
	__type(value, struct thread);
	__uint(max_entries, 16384);
} threads SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_LRU_HASH);
	__type(key, __u64);
	__type(value, struct call);
	__uint(max_entries, 16384);
} calls SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_LRU_HASH);
	__type(key, struct stream_key);
	__type(value, __u64);
	__uint(max_entries, 16384);
} streams SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_RINGBUF);
	__uint(max_entries, 1 << 24);
} events SEC(".maps");

static __always_inline struct thread *current_thread(void)
{
	static const struct thread zero;
	__u64 id = bpf_get_current_pid_tgid();
	struct thread *t = bpf_map_lookup_elem(&threads, &id);

	if (t)
		return t;
	bpf_map_update_elem(&threads, &id, &zero, BPF_ANY);
	return bpf_map_lookup_elem(&threads, &id);
}

static __always_inline void mark_program(void)
{
	__u32 pid = bpf_get_current_pid_tgid() >> 32;
	__u8 one = 1;

	if (!bpf_map_lookup_elem(&programs, &pid))
		bpf_map_update_elem(&programs, &pid, &one, BPF_ANY);
}

static __always_inline int is_program(void)
{
	__u32 pid = bpf_get_current_pid_tgid() >> 32;

	return bpf_map_lookup_elem(&programs, &pid) != NULL;
}

static __always_inline void fill_header(struct header *h, __u8 kind)
{
	__u64 id = bpf_get_current_pid_tgid();

	__builtin_memset(h, 0, sizeof(*h));
	h->ktime_ns = bpf_ktime_get_ns();
	h->pid = id >> 32;
	h->tid = (__u32)id;
	h->kind = kind;
}

/* Reserving a fixed size is what the verifier can check, so pieces go into
 * the smallest of a few sizes. Reading straight into the ring buffer keeps
 * programs that preempt each other from mixing up their data. */
#define EMIT(room)                                                             \
	do {                                                                   \
		struct header *h = bpf_ringbuf_reserve(&events, sizeof(*h) + (room), 0); \
		if (!h)                                                        \
			break;                                                 \
		fill_header(h, EVENT_DATA);                                    \
		h->session = e->session;                                       \
		h->offset = e->offset + at;                                    \
		h->dir = e->dir;                                               \
		h->unsent = e->unsent;                                         \
		h->size = size;                                                \
		h->tuple = e->tuple;                                           \
		if (size <= (room) && !bpf_probe_read_user(h + 1, size, (const void *)(e->buf + at))) \
			h->len = size;                                         \
		bpf_ringbuf_submit(h, 0);                                      \
	} while (0)

struct emission {
	struct tuple tuple;
	__u64 session;
	__u64 offset;
	__u64 buf;
	__u64 len;
	__u8 dir;
	__u8 unsent;
};

struct region {
	__u64 from;
	__u64 last;
};

static long load_page(__u32 i, struct region *r)
{
	__u64 at = r->from + (__u64)i * PAGE;
	__u8 byte;

	read_user(&byte, 1, (const void *)(at < r->last ? at : r->last));
	return at >= r->last;
}

/* emit_piece leaves e as it is. That way, the verifier needs to look at only
 * one round of the loop, however many there can be. */
static long emit_piece(__u32 i, struct emission *e)
{
	__u64 at = (__u64)i * CHUNK;
	__u32 size;

	if (at >= e->len)
		return 1;
	size = e->len - at > CHUNK ? CHUNK : (__u32)(e->len - at);
	if (size == 0 || size > CHUNK)
		return 1;
	/* Load all of it first: waiting with a reserved event would hold up the
	 * events of everyone else. */
	if (can_wait) {
		struct region r = { .from = e->buf + at, .last = e->buf + at + size - 1 };

		bpf_loop(CHUNK / PAGE + 1, load_page, &r, 0);
	}
	if (size <= 1024)
		EMIT(1024);
	else if (size <= 4096)
		EMIT(4096);
	else
		EMIT(CHUNK);
	return 0;
}

/* The offset always moves on by the full length, so whatever does not reach
 * the ring buffer shows up as a gap. */
static __always_inline void emit_data(__u64 session, __u8 dir, __u8 unsent,
				      const struct tuple *tuple, __u64 buf, __u64 len)
{
	struct stream_key key = {
		.session = session,
		.pid = bpf_get_current_pid_tgid() >> 32,
		.dir = dir,
	};
	struct emission e;
	__u64 *known = bpf_map_lookup_elem(&streams, &key);
	__u64 end;

	__builtin_memset(&e, 0, sizeof(e));
	e.session = session;
	e.offset = known ? *known : 0;
	e.buf = buf;
	e.len = len;
	e.dir = dir;
	e.unsent = unsent;
	if (tuple)
		e.tuple = *tuple;
	end = e.offset + len;
	bpf_map_update_elem(&streams, &key, &end, BPF_ANY);
	bpf_loop(MAX_CHUNKS, emit_piece, &e, 0);
}

/* BoringSSL: int SSL_write(SSL *ssl, const void *buf, int num), and the same
 * for SSL_read. Both return the number of bytes, or an error. */

static __always_inline void save_call(struct pt_regs *ctx)
{
	__u64 id = bpf_get_current_pid_tgid();
	struct call c = { .session = ctx->di, .buf = ctx->si };

	bpf_map_update_elem(&calls, &id, &c, BPF_ANY);
}

static __always_inline int take_call(struct call *out)
{
	__u64 id = bpf_get_current_pid_tgid();
	struct call *c = bpf_map_lookup_elem(&calls, &id);

	if (!c)
		return 0;
	*out = *c;
	bpf_map_delete_elem(&calls, &id);
	return 1;
}

SEC("uprobe.s/ssl_write")
int on_ssl_write(struct pt_regs *ctx)
{
	struct thread *t;

	mark_program();
	save_call(ctx);
	t = current_thread();
	if (t)
		t->sent.family = 0;
	return 0;
}

SEC("uretprobe.s/ssl_write")
int on_ssl_write_return(struct pt_regs *ctx)
{
	struct thread *t = current_thread();
	__s32 n = (__s32)ctx->ax;
	struct call c;

	if (!take_call(&c) || n <= 0 || !t)
		return 0;
	/* Some programs send the encrypted data within the call, others right
	 * after it. */
	if (!t->sent.family)
		t->unsent = 1;
	emit_data(c.session, DIR_WRITE, !t->sent.family, &t->sent, c.buf, (__u32)n);
	return 0;
}

SEC("uprobe.s/ssl_read")
int on_ssl_read(struct pt_regs *ctx)
{
	struct thread *t;

	mark_program();
	save_call(ctx);
	t = current_thread();
	/* Only the first session to read after a receive is known to have been
	 * the one that it was for. */
	if (t && !t->reader)
		t->reader = ctx->di;
	return 0;
}

SEC("uretprobe.s/ssl_read")
int on_ssl_read_return(struct pt_regs *ctx)
{
	struct thread *t = current_thread();
	__s32 n = (__s32)ctx->ax;
	struct call c;

	if (!take_call(&c) || !t)
		return 0;
	if (!t->reader) /* received within this call */
		t->reader = c.session;
	if (n > 0)
		emit_data(c.session, DIR_READ, 0, t->reader == c.session ? &t->received : NULL,
			  c.buf, (__u32)n);
	return 0;
}

/* AWS-LC, one level lower: it encrypts and decrypts single TLS records.
 *
 * int EVP_AEAD_CTX_seal(ctx, out, *out_len, max_out, nonce, nonce_len,
 *                       in, in_len, ad, ad_len)
 * and the same for EVP_AEAD_CTX_open. The last four are on the stack. */

static __always_inline __u64 stack_arg(struct pt_regs *ctx, int n)
{
	__u64 v = 0;

	read_user(&v, sizeof(v), (const void *)(ctx->sp + 8 * (n + 1)));
	return v;
}

/* application_data returns how much of a record is application data. The
 * additional data identifies TLS records and tells their version: 1.2 has
 * the type in there, 1.3 appends it to the encrypted part. */
static __always_inline __u64 application_data(__u64 ad, __u64 ad_len, __u64 buf, __u64 len)
{
	__u8 h[13] = {};
	__u8 type = 0;

	if (len == 0 || len > CHUNK + 256)
		return 0;
	if (ad_len == 5) {
		if (read_user(h, 5, (const void *)ad) ||
		    h[0] != TLS_APPLICATION_DATA || h[1] != 3 || h[2] != 3)
			return 0;
		if (read_user(&type, 1, (const void *)(buf + len - 1)) ||
		    type != TLS_APPLICATION_DATA)
			return 0;
		return len - 1;
	}
	if (ad_len == 13) {
		if (read_user(h, 13, (const void *)ad) ||
		    h[8] != TLS_APPLICATION_DATA || h[9] != 3 || h[10] != 3)
			return 0;
		return len;
	}
	return 0;
}

SEC("uprobe.s/aead_seal")
int on_aead_seal(struct pt_regs *ctx)
{
	__u64 buf = stack_arg(ctx, 0);
	__u64 len = stack_arg(ctx, 1);
	struct thread *t;

	mark_program();
	len = application_data(stack_arg(ctx, 2), stack_arg(ctx, 3), buf, len);
	if (!len)
		return 0;
	t = current_thread();
	if (t)
		t->unsent = 1;
	emit_data(ctx->di, DIR_WRITE, 1, NULL, buf, len);
	return 0;
}

SEC("uprobe.s/aead_open")
int on_aead_open(struct pt_regs *ctx)
{
	__u64 id = bpf_get_current_pid_tgid();
	struct call c = {
		.session = ctx->di,
		.buf = ctx->si,
		.len = ctx->dx, /* where the length will be */
		.ad = stack_arg(ctx, 2),
		.ad_len = stack_arg(ctx, 3),
	};

	mark_program();
	bpf_map_update_elem(&calls, &id, &c, BPF_ANY);
	return 0;
}

SEC("uretprobe.s/aead_open")
int on_aead_open_return(struct pt_regs *ctx)
{
	struct thread *t = current_thread();
	struct call c;
	__u64 len = 0;

	if (!take_call(&c) || (__s32)ctx->ax != 1 || !t)
		return 0;
	if (read_user(&len, sizeof(len), (const void *)c.len))
		return 0;
	len = application_data(c.ad, c.ad_len, c.buf, len);
	if (len)
		emit_data(c.session, DIR_READ, 0, &t->received, c.buf, len);
	return 0;
}

/* Sockets */

static __always_inline int read_tuple(struct sock *sk, struct tuple *t)
{
	__u16 family = 0;
	__be16 dport = 0;

	__builtin_memset(t, 0, sizeof(*t));
	bpf_probe_read_kernel(&family, sizeof(family),
			      __builtin_preserve_access_index(&sk->__sk_common.skc_family));
	if (family != AF_INET && family != AF_INET6)
		return 0;
	bpf_probe_read_kernel(&t->sport, sizeof(t->sport),
			      __builtin_preserve_access_index(&sk->__sk_common.skc_num));
	bpf_probe_read_kernel(&dport, sizeof(dport),
			      __builtin_preserve_access_index(&sk->__sk_common.skc_dport));
	t->dport = __builtin_bswap16(dport);
	if (family == AF_INET6) {
		bpf_probe_read_kernel(t->saddr, 16,
				      __builtin_preserve_access_index(&sk->__sk_common.skc_v6_rcv_saddr));
		bpf_probe_read_kernel(t->daddr, 16,
				      __builtin_preserve_access_index(&sk->__sk_common.skc_v6_daddr));
	} else {
		bpf_probe_read_kernel(t->saddr, 4,
				      __builtin_preserve_access_index(&sk->__sk_common.skc_rcv_saddr));
		bpf_probe_read_kernel(t->daddr, 4,
				      __builtin_preserve_access_index(&sk->__sk_common.skc_daddr));
	}
	t->family = family;
	return 1;
}

static __always_inline void emit_socket(__u8 kind, const struct tuple *tuple)
{
	struct header *h = bpf_ringbuf_reserve(&events, sizeof(*h), 0);

	if (!h)
		return;
	fill_header(h, kind);
	h->tuple = *tuple;
	bpf_ringbuf_submit(h, 0);
}

SEC("fentry/tcp_sendmsg")
int on_tcp_sendmsg(__u64 *ctx)
{
	struct tuple tuple;
	struct thread *t;

	if (!is_program() || !read_tuple((struct sock *)ctx[0], &tuple))
		return 0;
	t = current_thread();
	if (!t)
		return 0;
	t->sent = tuple;
	if (t->unsent) {
		t->unsent = 0;
		emit_socket(EVENT_SENT, &tuple);
	}
	return 0;
}

SEC("fentry/tcp_recvmsg")
int on_tcp_recvmsg(__u64 *ctx)
{
	struct tuple tuple;
	struct thread *t;

	if (!is_program() || !read_tuple((struct sock *)ctx[0], &tuple))
		return 0;
	t = current_thread();
	if (!t)
		return 0;
	t->received = tuple;
	t->reader = 0;
	return 0;
}

SEC("fentry/tcp_close")
int on_tcp_close(__u64 *ctx)
{
	struct tuple tuple;

	if (is_program() && read_tuple((struct sock *)ctx[0], &tuple))
		emit_socket(EVENT_CLOSED, &tuple);
	return 0;
}
