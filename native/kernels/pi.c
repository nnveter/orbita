#include "io.h"
// The same global denominator is used by every disjoint half-open interval.
void _start(void){
    readInput();
    U n=number(),begin=number(),end=number();
    check(begin<end && end<=n && n<=10000000000ULL);
    double sum=0,correction=0;
    for(U i=begin;i<end;i++){
        double x=(i+0.5)/n;
        double y=4.0/(1.0+x*x)-correction;
        double next=sum+y;
        correction=(next-sum)-y;
        sum=next;
    }
    integer((I)(sum/n*1e17+0.5));
    flush();
}
