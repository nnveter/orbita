from orbita import Cluster


def calculate(x):
    return x ** 2


if __name__ == "__main__":
    cluster = Cluster()
    values = cluster.map(calculate, range(10000), cpu=4, memory_mib=1024)
    assert values == [x*x for x in range(10000)]
    print(sum(values))
